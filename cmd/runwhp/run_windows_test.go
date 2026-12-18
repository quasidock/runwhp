//go:build windows

package main

import (
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/vm"
)

func TestParseMemory(t *testing.T) {
	want := map[string]uint64{
		"512m": 512 << 20, "1g": 1 << 30, "1.5g": 1536 << 20, "300M": 300 << 20,
		"200000k":   196 << 20, // rounded up to 2 MiB
		"134217728": 128 << 20,
	}
	maxMem := vm.MaxMemory()
	if maxMem >= 4<<30 {
		want["4g"] = 4 << 30 // above the device windows
	}
	want[fmt.Sprintf("%dm", maxMem>>20)] = maxMem
	want[""] = max(maxMem/2&^(2<<20-1), 512<<20)
	for in, want := range want {
		got, err := parseMemory(in)
		if err != nil || got != want {
			t.Errorf("parseMemory(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"x", "-1g", "64m", "512", fmt.Sprintf("%dm", maxMem>>20+2)} {
		if _, err := parseMemory(in); err == nil {
			t.Errorf("parseMemory(%q) accepted", in)
		}
	}
}

func TestParseCPUs(t *testing.T) {
	for _, c := range []struct {
		in         string
		host, want int
	}{
		{"", 2, 2}, {"", 16, 4}, {"", 1, 1}, {"1", 16, 1}, {" 4 ", 16, 4}, {"16", 16, 16}, {"64", 128, 64},
	} {
		got, err := parseCPUs(c.in, c.host)
		if err != nil || got != c.want {
			t.Errorf("parseCPUs(%q, %d) = %d, %v; want %d", c.in, c.host, got, err, c.want)
		}
	}
	for _, c := range []struct {
		in, msg string
		host    int
	}{
		{"0", "between 1 and 16, the logical processors", 16},
		{"-1", "between 1 and 16", 16},
		{"17", "between 1 and 16", 16},
		{"65", "between 1 and 64", 128},
		{"1.5", "whole number", 16},
		{"2.0", "whole number", 16},
		{"abc", "invalid --cpus", 16},
	} {
		if _, err := parseCPUs(c.in, c.host); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("parseCPUs(%q, %d): %v; want an error saying %q", c.in, c.host, err, c.msg)
		}
	}
}

func TestCPUTime(t *testing.T) {
	for _, c := range []struct {
		cpus          string
		quota, period int64
		want          int64
		msg           string
	}{
		{"", 0, 0, 0, ""}, {"0", 0, 0, 0, ""}, {"0.5", 0, 0, 5e8, ""}, {" 1.5 ", 0, 0, 15e8, ""}, {"16", 0, 0, 16e9, ""}, {"0.01", 0, 0, 1e7, ""},
		{"", 50000, 0, 5e8, ""}, {"", 150000, 50000, 3e9, ""}, {"", -1, 0, 0, ""}, {"", 9000000, 0, 16e9, ""},
		{"1", 50000, 0, 0, "conflicting options: Nano CPUs and CPU Quota"},
		{"1", 0, 50000, 0, "conflicting options: Nano CPUs and CPU Period"},
		{"0.001", 0, 0, 0, "between 0.01 and 16, the logical"}, {"-1", 0, 0, 0, "between 0.01 and 16"}, {"16.5", 0, 0, 0, "between 0.01 and 16"},
		{"x", 0, 0, 0, "invalid --cpus"}, {"NaN", 0, 0, 0, "invalid --cpus"}, {"", 10, 0, 0, "cfs quota"},
	} {
		nano, err := parseNanoCPUs(c.cpus)
		if err == nil {
			nano, err = cpuTime(nano, c.quota, c.period, 16)
		}
		if c.msg == "" && (err != nil || nano != c.want) || c.msg != "" && (err == nil || !strings.Contains(err.Error(), c.msg)) {
			t.Errorf("--cpus %q, %d of %d: %d, %v; want %d %s", c.cpus, c.quota, c.period, nano, err, c.want, c.msg)
		}
	}
}

func TestInteractiveFlags(t *testing.T) {
	for _, args := range [][]string{{"-it"}, {"-ti"}, {"-i", "-t"}, {"--interactive", "--tty"}} {
		var o runOptions
		fs := runFlags(&o)
		fs.SetOutput(io.Discard)
		if err := fs.Parse(append(args, "alpine", "sh")); err != nil || !o.interactive || !o.tty || fs.Arg(0) != "alpine" {
			t.Errorf("%q: err %v, interactive %v, tty %v, args %q", args, err, o.interactive, o.tty, fs.Args())
		}
	}
}

// TestInitFlags checks Docker's --init, a switch, beside runwhp's own
// guest init, --guest-init PATH.
func TestInitFlags(t *testing.T) {
	var o runOptions
	fs := runFlags(&o)
	fs.SetOutput(io.Discard)
	if err := fs.Parse([]string{"--init", "--guest-init", `out\runwhp-init`, "alpine", "sh"}); err != nil ||
		!o.init || o.guestInit != `out\runwhp-init` || fs.Arg(0) != "alpine" {
		t.Errorf("err %v, init %v, guest init %q, args %q", err, o.init, o.guestInit, fs.Args())
	}
	s, err := parseRunOptions(&o, false, fs.Args())
	if err != nil || !s.init || s.guestInit != `out\runwhp-init` {
		t.Errorf("err %v, init %v, guest init %q", err, s.init, s.guestInit)
	}
}

func TestParsePublish(t *testing.T) {
	for in, want := range map[string]string{
		"8080:80":             "127.0.0.1:8080->80/tcp",
		"8080:80/tcp":         "127.0.0.1:8080->80/tcp",
		"0.0.0.0:8080:80":     "0.0.0.0:8080->80/tcp",
		"192.168.1.5:443:443": "192.168.1.5:443->443/tcp",
		"[::1]:8080:80":       "[::1]:8080->80/tcp",
		":8080:80":            "127.0.0.1:8080->80/tcp",
		"80":                  "127.0.0.1:0->80/tcp",
		"80/tcp":              "127.0.0.1:0->80/tcp",
		"127.0.0.1::80":       "127.0.0.1:0->80/tcp",
		"0.0.0.0::80":         "0.0.0.0:0->80/tcp",
		"0:80":                "127.0.0.1:0->80/tcp",
		"[::1]::80":           "[::1]:0->80/tcp",
		"53:53/udp":           "127.0.0.1:53->53/udp",
		"53/udp":              "127.0.0.1:0->53/udp",
		"0.0.0.0:5353:53/UDP": "0.0.0.0:5353->53/udp",
	} {
		got, err := parsePublish(in)
		if err == nil {
			// Without an address, planNetwork gives it the default ones.
			got = publishOn([]netstack.Port{got}, []netip.Addr{netip.MustParseAddr("127.0.0.1")})[0]
		}
		if err != nil || got.String() != want {
			t.Errorf("parsePublish(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	// One without an address is published on each default address, in
	// their order; one with one, on it alone.
	defaults := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}
	for in, want := range map[string]string{
		"8080:80":           "[127.0.0.1:8080->80/tcp [::1]:8080->80/tcp]",
		"53/udp":            "[127.0.0.1:0->53/udp [::1]:0->53/udp]",
		"127.0.0.1:8080:80": "[127.0.0.1:8080->80/tcp]",
		"[::1]:8080:80":     "[[::1]:8080->80/tcp]",
	} {
		p, err := parsePublish(in)
		if got := fmt.Sprint(publishOn([]netstack.Port{p}, defaults)); err != nil || got != want {
			t.Errorf("-p %s: %v, %v; want %s", in, got, err, want)
		}
	}
	for in, msg := range map[string]string{
		"9:9/sctp":        "sctp ports cannot be published",
		"8000-8010:80":    "ranges",
		"8080:0":          "not a port",
		"8080:70000":      "not a port",
		"localhost:80:80": "not an IP address",
	} {
		if _, err := parsePublish(in); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("parsePublish(%q) error = %v, want one mentioning %q", in, err, msg)
		}
	}
}

func TestExposeAndPublishAll(t *testing.T) {
	for in, want := range map[string][]string{
		"80":        {"80/tcp"},
		"53/udp":    {"53/udp"},
		"8000-8002": {"8000/tcp", "8001/tcp", "8002/tcp"},
	} {
		got, err := parseExpose(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("parseExpose(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "80/xyz", "90-80", "80-x"} {
		if _, err := parseExpose(in); err == nil {
			t.Errorf("parseExpose(%q) was taken", in)
		}
	}

	loopback := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	pub := func(s string) netstack.Port {
		p, err := parsePublish(s)
		if err != nil {
			t.Fatal(err)
		}
		return publishOn([]netstack.Port{p}, loopback)[0]
	}
	image := map[string]struct{}{"6379/tcp": {}, "53/udp": {}, "9000": {}, "132/sctp": {}}
	published := []netstack.Port{pub("8080:80"), pub("5000:5000/udp")}
	exposed := exposedPorts(image, []string{"443/tcp", "6379/tcp", "53/tcp"}, published)
	if want := []string{"53/tcp", "53/udp", "80/tcp", "132/sctp", "443/tcp", "5000/udp", "6379/tcp", "9000/tcp"}; !reflect.DeepEqual(exposed, want) {
		t.Errorf("exposed %q, want %q", exposed, want)
	}
	more, skipped := publishAll(exposed, published, loopback)
	var got []string
	for _, p := range more {
		got = append(got, p.String())
	}
	if want := []string{"127.0.0.1:0->53/tcp", "127.0.0.1:0->53/udp", "127.0.0.1:0->443/tcp", "127.0.0.1:0->6379/tcp", "127.0.0.1:0->9000/tcp"}; !reflect.DeepEqual(got, want) {
		t.Errorf("-P published %q, want %q", got, want)
	}
	more, _ = publishAll([]string{"80/tcp"}, nil, []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")})
	if got := fmt.Sprint(more); got != "[127.0.0.1:0->80/tcp [::1]:0->80/tcp]" {
		t.Errorf("-P on two addresses: %s", got)
	}
	if !reflect.DeepEqual(skipped, []string{"132/sctp"}) {
		t.Errorf("-P skipped %q", skipped)
	}

	// The published ports while a container runs are those bound; before
	// and after, those asked for.
	cfg := &container.Config{Publish: []netstack.Port{pub("80")}}
	bound := []netstack.Port{pub("49152:80")}
	if got := container.Published(cfg, container.State{Status: container.Running, Ports: bound}); !reflect.DeepEqual(got, bound) {
		t.Errorf("running: %v", got)
	}
	if got := container.Published(cfg, container.State{Status: container.Stopped, Ports: bound}); !reflect.DeepEqual(got, cfg.Publish) {
		t.Errorf("stopped: %v", got)
	}
}

func TestParseNetworkFlags(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	front, err := st.Create("front")
	if err != nil {
		t.Fatal(err)
	}
	back, err := st.Create("back")
	if err != nil {
		t.Fatal(err)
	}

	n, err := parseNetworkFlags(root, networkFlags{publish: []string{"8080:80"}, addHosts: []string{"h:host-gateway", "x:1.2.3.4"}})
	// -p 8080:80 listens on 127.0.0.1 and ::1, where the host has IPv6.
	ports := "[127.0.0.1:8080->80/tcp [::1]:8080->80/tcp]"
	if !netstack.HasIPv6Loopback() {
		ports = "[127.0.0.1:8080->80/tcp]"
	}
	if err != nil || !n.enabled || n.mode != "user" || n.networks != nil || !n.hostGateway || fmt.Sprint(n.publish) != ports || len(n.hosts) != 2 {
		t.Fatalf("default: %+v, %v", n, err)
	}
	for _, m := range []string{"bridge", "default", "user"} {
		if n, err := parseNetworkFlags(root, networkFlags{modes: []string{m}}); err != nil || !n.enabled || n.mode != "user" {
			t.Errorf("%s: %+v, %v", m, n, err)
		}
	}
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"none"}, addHosts: []string{"x:1.2.3.4"}})
	if err != nil || n.enabled || n.mode != "none" || len(n.hosts) != 1 {
		t.Errorf("none: %+v, %v", n, err)
	}

	// Named networks: sorted, the mode the first given, --network-alias
	// and --ip on the first given, the advanced form on others.
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"front", "name=back,alias=db,alias=pg,ip=172.19.0.9"}, aliases: []string{"web"}, ip: "172.18.0.7"})
	want := []container.Attachment{
		{Network: back.ID, Name: "back", Aliases: []string{"db", "pg"}, IPv4: "172.19.0.9"},
		{Network: front.ID, Name: "front", Aliases: []string{"web"}, IPv4: "172.18.0.7"},
	}
	if err != nil || !n.enabled || n.mode != "front" || !reflect.DeepEqual(n.networks, want) {
		t.Errorf("named: %+v, %v", n, err)
	}
	if n, err := parseNetworkFlags(root, networkFlags{modes: []string{front.ID[:6]}}); err != nil || n.networks[0].Name != "front" {
		t.Errorf("by ID prefix: %+v, %v", n, err)
	}

	// --ip6 and ip6= give IPv6 addresses on a network made with --ipv6.
	six, err := st.CreateWith("six", network.CreateOptions{IPv6: true, Subnet6: netip.MustParsePrefix("fd51:7::/64")})
	if err != nil {
		t.Fatal(err)
	}
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"six", "name=back,ip=172.19.0.9"}, ip6: "fd51:7::9"})
	want = []container.Attachment{
		{Network: back.ID, Name: "back", IPv4: "172.19.0.9"},
		{Network: six.ID, Name: "six", IPv6: "fd51:7::9"},
	}
	if err != nil || n.mode != "six" || !reflect.DeepEqual(n.networks, want) {
		t.Errorf("--ip6: %+v, %v", n, err)
	}
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"front", "name=six,ip6=fd51:7::a"}})
	if err != nil || n.networks[1].IPv6 != "fd51:7::a" {
		t.Errorf("ip6=: %+v, %v", n, err)
	}

	// The publishing network's host_binding_ipv4 is where a port given no
	// address listens; an internal network publishes nothing, so its own
	// is not.
	if _, err := st.CreateWith("bound", network.CreateOptions{Options: map[string]string{network.OptHostBinding: "127.0.0.2"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWith("aa-inside", network.CreateOptions{Internal: true, Options: map[string]string{network.OptHostBinding: "127.0.0.3"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		modes   []string
		publish string
		want    string
	}{
		{[]string{"bound"}, "8080:80", "[127.0.0.2:8080->80/tcp]"},
		{[]string{"bound"}, "[::1]:8080:80", "[[::1]:8080->80/tcp]"},
		{[]string{"aa-inside", "bound"}, "8080:80", "[127.0.0.2:8080->80/tcp]"},
		{[]string{"bound", "back"}, "8080:80", ports},
	} {
		n, err := parseNetworkFlags(root, networkFlags{modes: c.modes, publish: []string{c.publish}})
		if err != nil || fmt.Sprint(n.publish) != c.want {
			t.Errorf("%v -p %s: %v, %v, want %s", c.modes, c.publish, n.publish, err, c.want)
		}
	}

	// --mac-address goes on the first network given, mac-address= on its
	// own; on the default network it is the guest's NIC's.
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"front", "name=back,mac-address=02-00-00-AA-BB-01"}, mac: "02:00:00:aa:bb:02"})
	if err != nil || n.networks[0].MAC != "02:00:00:aa:bb:01" || n.networks[1].MAC != "02:00:00:aa:bb:02" {
		t.Errorf("--mac-address: %+v, %v", n, err)
	}
	if n, err := parseNetworkFlags(root, networkFlags{mac: "02:00:00:aa:bb:03"}); err != nil || n.mac != "02:00:00:aa:bb:03" {
		t.Errorf("--mac-address on the default network: %+v, %v", n, err)
	}

	// A container not found is looked for again as the container starts,
	// as Docker does; --dns-search and --dns-option pass.
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"container:x"}, dnsSearch: []string{"example.com"}, dnsOptions: []string{"ndots:2"}})
	if err != nil || n.mode != "container:x" || n.enabled || n.hostname != "" {
		t.Errorf("container:x: %+v, %v", n, err)
	}

	// The host's network: its name, the host's, and -p's ports discarded,
	// as Docker says; --dns and --add-host taken.
	hostname, _ := os.Hostname()
	n, err = parseNetworkFlags(root, networkFlags{modes: []string{"host"}, publish: []string{"8080:80", "53:53/udp"}, publishAll: true, expose: []string{"9000"},
		dns: []string{"1.1.1.1"}, addHosts: []string{"x:1.2.3.4"}})
	if err != nil || !n.enabled || n.mode != "host" || n.networks != nil || n.publish != nil || n.hostname != hostname ||
		fmt.Sprint(n.warnings) != "[Published ports are discarded when using host network mode]" || fmt.Sprint(n.expose) != "[80/tcp 53/udp]" ||
		fmt.Sprint(n.dns.servers) != "[1.1.1.1]" || len(n.hosts) != 1 {
		t.Errorf("host: %+v, %v", n, err)
	}
	if n, err := parseNetworkFlags(root, networkFlags{modes: []string{"host"}}); err != nil || n.warnings != nil || n.expose != nil {
		t.Errorf("host without -p: %+v, %v", n, err)
	}

	for _, c := range []struct {
		f    networkFlags
		want string
	}{
		{networkFlags{modes: []string{"host", "front"}}, "conflicting options: cannot attach both user-defined and non-user-defined network-modes"},
		{networkFlags{modes: []string{"front", "host"}}, "conflicting options: cannot attach both user-defined and non-user-defined network-modes"},
		{networkFlags{modes: []string{"host"}, aliases: []string{"a"}}, "network-scoped aliases are only supported for user-defined networks"},
		{networkFlags{modes: []string{"name=host,alias=a"}}, "network-scoped aliases are only supported for user-defined networks"},
		{networkFlags{modes: []string{"host"}, ip: "172.17.0.99"}, "invalid config for network host: invalid endpoint settings:\n* user-specified IP address is supported on user-defined networks only\n* no configured subnet contains IP address 172.17.0.99"},
		{networkFlags{modes: []string{"host"}, ip6: "fd00::9"}, "no configured subnet contains IP address fd00::9"},
		{networkFlags{modes: []string{"HOST"}}, "network HOST not found"},
		{networkFlags{modes: []string{"container:x", "front"}}, "conflicting options: cannot attach both user-defined and non-user-defined network-modes"},
		{networkFlags{modes: []string{"container:x"}, aliases: []string{"a"}}, "network-scoped aliases are only supported for user-defined networks"},
		{networkFlags{modes: []string{"container:x"}, ip: "10.0.2.9"}, "user-specified IP address is supported on user-defined networks only"},
		{networkFlags{modes: []string{"container:x"}, publish: []string{"8080:80"}}, "conflicting options: port publishing and the container type network mode"},
		{networkFlags{modes: []string{"container:x"}, publishAll: true}, "conflicting options: port publishing and the container type network mode"},
		{networkFlags{modes: []string{"container:x"}, expose: []string{"80"}}, "conflicting options: port exposing and the container type network mode"},
		{networkFlags{modes: []string{"container:x"}, dns: []string{"1.1.1.1"}}, "conflicting options: dns and the network mode"},
		{networkFlags{modes: []string{"container:x"}, addHosts: []string{"h:1.2.3.4"}}, "conflicting options: custom host-to-IP mapping and the network mode"},
		{networkFlags{modes: []string{"container:"}}, "invalid network mode: invalid container format container:<name|id>"},
		{networkFlags{modes: []string{"nosuch"}}, "network nosuch not found"},
		{networkFlags{modes: []string{"front", "bridge"}}, "conflicting options: cannot attach both user-defined and non-user-defined network-modes"},
		{networkFlags{modes: []string{"none", "front"}}, "conflicting options"},
		{networkFlags{modes: []string{"front", "front"}}, "more than once"},
		{networkFlags{aliases: []string{"a"}}, "network-scoped aliases are only supported for user-defined networks"},
		{networkFlags{ip: "10.0.2.9"}, "user-specified IP address is supported on user-defined networks only"},
		{networkFlags{modes: []string{"front"}, ip: "172.19.0.2"}, "invalid config for network front: invalid endpoint settings:\nno configured subnet contains IP address 172.19.0.2"},
		{networkFlags{modes: []string{"front"}, ip: "fe80::1"}, "invalid IPv4 address"},
		{networkFlags{modes: []string{"front"}, ip6: "fd51:7::9"}, "invalid config for network front: invalid endpoint settings:\nno configured subnet contains IP address fd51:7::9"},
		{networkFlags{modes: []string{"six"}, ip6: "fd51:8::9"}, "no configured subnet contains IP address fd51:8::9"},
		{networkFlags{modes: []string{"six"}, ip6: "172.19.0.2"}, "invalid IPv6 address: 172.19.0.2"},
		{networkFlags{modes: []string{"six"}, ip6: "::ffff:172.19.0.2"}, "invalid IPv6 address"},
		{networkFlags{modes: []string{"name=six,ip6=fd51:7::2"}, ip6: "fd51:7::3"}, "conflicting options: cannot specify both --ip6 and per-network IPv6 address"},
		{networkFlags{ip6: "fd51:7::9"}, "user-specified IP address is supported on user-defined networks only"},
		{networkFlags{modes: []string{"container:x"}, ip6: "fd51:7::9"}, "user-specified IP address is supported on user-defined networks only"},
		{networkFlags{modes: []string{"name=front,mac-address=02:00:00:00:00:01"}, mac: "02:00:00:00:00:02"}, "conflicting options: cannot specify both --mac-address and per-network MAC address"},
		{networkFlags{modes: []string{"name=front,mac-address=zz"}}, "zz is not a valid mac address"},
		{networkFlags{mac: "01:00:5e:00:00:01"}, "01:00:5e:00:00:01 is a multicast address"},
		{networkFlags{mac: "02:00:00:00:00:01:02:03"}, "is not a valid mac address"},
		{networkFlags{modes: []string{"name=front,alias=a"}, aliases: []string{"b"}}, "conflicting options"},
		{networkFlags{modes: []string{"none"}, publish: []string{"8080:80"}}, "--network none"},
		{networkFlags{modes: []string{"none"}, addHosts: []string{"h:host-gateway"}}, "--network none"},
		{networkFlags{publish: []string{"bad"}}, "-p bad"},
	} {
		if _, err := parseNetworkFlags(root, c.f); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.f, err, c.want)
		}
	}
}

func TestNetworkFlags(t *testing.T) {
	var o runOptions
	fs := runFlags(&o)
	fs.SetOutput(io.Discard)
	args := []string{"--net", "none", "-p", "1:2", "--publish", "3:4", "--add-host", "a:1.1.1.1", "alpine"}
	if err := fs.Parse(args); err != nil || !reflect.DeepEqual([]string(o.networks), []string{"none"}) || len(o.publish) != 2 || len(o.addHosts) != 1 {
		t.Errorf("parsed %+v, %v", o, err)
	}
	o = runOptions{}
	fs = runFlags(&o)
	args = []string{"--network", "a", "--net", "b", "--network-alias", "x", "--network-alias", "y", "--ip", "172.18.0.2", "alpine"}
	if err := fs.Parse(args); err != nil || len(o.networks) != 2 || len(o.aliases) != 2 || o.ip != "172.18.0.2" {
		t.Errorf("parsed %+v, %v", o, err)
	}
}

func TestParseRunOptions(t *testing.T) {
	parse := func(args ...string) (runSpec, error) {
		var o runOptions
		fs := runFlags(&o)
		fs.SetOutput(io.Discard)
		if err := fs.Parse(args); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		set := false
		fs.Visit(func(f *flag.Flag) { set = set || f.Name == "entrypoint" })
		return parseRunOptions(&o, set, fs.Args())
	}
	s, err := parse("--entrypoint", "/bin/sh", "-e", "A=1", "-w", "/w", "--rm", "-p", "8080:80", "--network-alias", "x", "--network", "n", "alpine", "-c", "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	if s.image != "alpine" || !reflect.DeepEqual(s.command, []string{"-c", "echo hi"}) || !s.entrypointSet ||
		!reflect.DeepEqual(s.entrypoint, []string{"/bin/sh"}) || !s.rm || s.workdir != "/w" || !reflect.DeepEqual(s.env, []string{"A=1"}) {
		t.Errorf("parsed %+v", s)
	}
	if len(s.network.attach) != 1 || s.network.attach[0].name != "n" || !reflect.DeepEqual(s.network.attach[0].aliases, []string{"x"}) ||
		len(s.network.publish) != 1 || s.network.publish[0].Guest != 80 {
		t.Errorf("network %+v", s.network)
	}
	if s, err := parse("--entrypoint", "", "alpine"); err != nil || !s.entrypointSet || s.entrypoint != nil {
		t.Errorf("empty entrypoint: %+v, %v", s, err)
	}
	if s, err := parse("alpine"); err != nil || s.entrypointSet || s.memory == 0 || s.nanoCPUs != 0 || s.storageSize == 0 || len(s.network.attach) != 0 {
		t.Errorf("defaults: %+v, %v", s, err)
	}
	if s, err := parse("--layer", "a.ext4", "sh", "-c", "x"); err != nil || s.image != "" || !reflect.DeepEqual(s.command, []string{"sh", "-c", "x"}) {
		t.Errorf("layers: %+v, %v", s, err)
	}
	// --cpuset-cpus: a vCPU for each CPU, unless --cpus asks fewer.
	for _, c := range []struct {
		args       []string
		cpus       int
		nano, want int64
	}{
		{[]string{"--cpuset-cpus", "0,1", "alpine"}, 2, 0, 2e9},
		{[]string{"--cpuset-cpus", "1", "--cpus", "4", "alpine"}, 1, 0, 4e9},
		{[]string{"--cpuset-cpus", "0-1", "--cpus", "1.5", "--cpuset-mems", "0", "alpine"}, 2, 15e8, 15e8},
	} {
		s, err := parse(c.args...)
		if err != nil {
			t.Errorf("%q: %v", c.args, err)
			continue
		}
		var cfg container.Config
		setCPUs(&cfg, &s)
		if cfg.VCPUs() != c.cpus || cfg.NanoCPUs != c.nano || cfg.AllNanoCPUs() != c.want || cfg.CpusetCpus != s.cpusetCpus || cfg.CpusetMems != s.cpusetMems {
			t.Errorf("%q: %+v", c.args, cfg)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "no image given"},
		{[]string{"--rm", "--restart", "always", "alpine"}, "both --restart and --rm"},
		{[]string{"-m", "1x", "alpine"}, "invalid memory size"},
		{[]string{"--expose", "80/xyz", "alpine"}, "invalid protocol"},
		{[]string{"--expose", "90-80", "alpine"}, "invalid range"},
		{[]string{"--cpuset-cpus", "0-999", "alpine"}, "Requested CPUs are not available - requested 0-999, available: 0-"},
		{[]string{"--cpuset-cpus", "3-1", "alpine"}, "Invalid value 3-1 for cpuset cpus: invalid format: 3-1"},
		{[]string{"--cpuset-mems", "64", "alpine"}, "Requested memory nodes are not available - requested 64, available: 0"},
		{[]string{"--cpuset-cpus", "0", "--network", "container:x", "alpine"}, "a container made with --network container:NAME runs in NAME's"},
	} {
		_, err := parse(c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want an error saying %q", c.args, err, c.want)
		}
	}
}

// --dns, --dns-search and --dns-option are checked as Docker checks them,
// reach the container's config from run's flags, the API and compose, and
// are refused with --network none in Docker's words.
func TestDNSFlags(t *testing.T) {
	d, err := parseDNS([]string{"192.0.2.53", "::ffff:192.0.2.54", "2001:db8::53"}, []string{"corp.test.", "."}, []string{"ndots:2", "timeout:1"})
	if err != nil || !reflect.DeepEqual(d.servers, []string{"192.0.2.53", "192.0.2.54", "2001:db8::53"}) ||
		!reflect.DeepEqual(d.search, []string{"corp.test", "."}) || !reflect.DeepEqual(d.options, []string{"ndots:2", "timeout:1"}) {
		t.Errorf("parsed %+v, %v", d, err)
	}
	for _, bad := range []struct{ servers, search, options []string }{
		{servers: []string{"dns.example"}}, {servers: []string{"fe80::53%eth0"}},
		{search: []string{"-bad"}}, {search: []string{"a b"}}, {search: []string{".x"}},
		{options: []string{"ndots:1 timeout:2"}}, {options: []string{""}},
	} {
		if _, err := parseDNS(bad.servers, bad.search, bad.options); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}

	root := t.TempDir()
	n, err := parseNetworkFlags(root, networkFlags{dns: []string{"192.0.2.53"}, dnsSearch: []string{"corp.test"}})
	if err != nil || !reflect.DeepEqual(n.dns.servers, []string{"192.0.2.53"}) || !reflect.DeepEqual(n.dns.search, []string{"corp.test"}) {
		t.Errorf("run's flags: %+v, %v", n.dns, err)
	}
	if _, err := parseNetworkFlags(root, networkFlags{modes: []string{"none"}, dnsOptions: []string{"ndots:1"}}); err == nil || err.Error() != "conflicting options: dns and the network mode" {
		t.Errorf("--network none --dns-option: %v", err)
	}

	req := createRun(t)
	req.HostConfig.DNS = []netip.Addr{netip.MustParseAddr("192.0.2.53")}
	req.HostConfig.DNSSearch, req.HostConfig.DNSOptions = []string{"."}, []string{"attempts:3"}
	s, _, err := specFromCreate(req)
	if err != nil || !reflect.DeepEqual(s.network.dns, dnsOptions{servers: []string{"192.0.2.53"}, search: []string{"."}, options: []string{"attempts:3"}}) {
		t.Errorf("API: %+v, %v", s.network.dns, err)
	}
}
