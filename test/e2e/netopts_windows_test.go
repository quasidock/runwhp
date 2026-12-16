//go:build windows

package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// hostIPv6 reports whether the host has an IPv6 loopback, where runwhp
// publishes ports given no address on ::1 as well.
var hostIPv6 = sync.OnceValue(func() bool {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err == nil {
		l.Close()
	}
	return err == nil
})

// loopbackLines is what port prints for a port published without an
// address on host port p: 127.0.0.1's, then ::1's where the host has IPv6,
// as Docker's lists 0.0.0.0's and then ::'s.
func loopbackLines(p string) string {
	if hostIPv6() {
		return "127.0.0.1:" + p + "\n[::1]:" + p + "\n"
	}
	return "127.0.0.1:" + p + "\n"
}

// loopbacks is how many addresses a port published without one listens on.
func loopbacks() int {
	if hostIPv6() {
		return 2
	}
	return 1
}

// firstAddr is the first address port prints for a port: its IPv4 one.
func firstAddr(out string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(first)
}

// newNetworkWith makes a network of the test's own with network create's
// options, removed when the test ends.
func newNetworkWith(t *testing.T, opts ...string) string {
	t.Helper()
	var b [4]byte
	rand.Read(b[:])
	name := "e2e-net-" + hex.EncodeToString(b[:])
	if r := cli(t, append(append([]string{"network", "create"}, opts...), name)...); r.code != 0 {
		t.Fatalf("network create %q: %+v", opts, r)
	}
	t.Cleanup(func() {
		if r := cli(t, "network", "rm", name); r.code != 0 {
			t.Errorf("removing network %s after the test: %+v", name, r)
		}
	})
	return name
}

// testSubnet is a /24 of 10.142/16 of the test's own, which no network
// runwhp picks a subnet for takes.
func testSubnet() string {
	var b [1]byte
	rand.Read(b[:])
	return fmt.Sprintf("10.142.%d.", b[0])
}

type networkInspectJSON struct {
	IPAM struct {
		Options map[string]string
		Config  []struct {
			Subnet, IPRange, Gateway string
			AuxiliaryAddresses       map[string]string
		}
	}
	Internal bool
	Options  map[string]string
}

func inspectNet(t *testing.T, name string) networkInspectJSON {
	t.Helper()
	var nets []networkInspectJSON
	r := cli(t, "network", "inspect", name)
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &nets) != nil || len(nets) != 1 {
		t.Fatalf("network inspect %s: %+v", name, r)
	}
	return nets[0]
}

// TestPublishLocalhost publishes ports given no address on 127.0.0.1 and
// ::1, one host port for both, so that a client that tries localhost as
// ::1 first, as Python's and .NET's do, finds it at once; an address given
// is the only one.
func TestPublishLocalhost(t *testing.T) {
	parallel(t)
	if !hostIPv6() {
		runwhp(t)
		t.Skip("the host has no IPv6 loopback")
	}
	name := newName(t)
	fixed := freePort(t)
	detached(t, "--name", name, "-p", fixed+":80", "-p", "81", "-p", "127.0.0.1::82", "--expose", "83", "-P", alpine, "sh", "-c",
		"for p in 81 82 83; do nc -lk -p $p -e echo served $p & done; exec nc -lk -p 80 -e echo served 80")
	ports := map[string]string{}
	for _, guest := range []string{"80", "81", "83"} {
		out := cli(t, "port", name, guest).stdout
		_, p, _ := net.SplitHostPort(firstAddr(out))
		if out != loopbackLines(p) || p == "0" {
			t.Fatalf("port %s: %q", guest, out)
		}
		ports[guest] = p
	}
	if ports["80"] != fixed {
		t.Errorf("port 80 at %s, want %s", ports["80"], fixed)
	}
	if out := cli(t, "port", name, "82").stdout; !strings.HasPrefix(out, "127.0.0.1:") || strings.Count(out, "\n") != 1 {
		t.Errorf("port 82, given an address: %q", out)
	}
	for guest, p := range ports {
		for _, host := range []string{"127.0.0.1", "::1"} {
			if got := tcpBody(t, net.JoinHostPort(host, p)); got != "served "+guest+"\n" {
				t.Errorf("%s at [%s]:%s: %q", guest, host, p, got)
			}
		}
	}
	if s := stateOf(t, name); !slices.Contains(s.Ports, "[::1]:"+fixed+"->80/tcp") || !slices.Contains(s.Ports, "127.0.0.1:"+fixed+"->80/tcp") {
		t.Errorf("state's ports %q", s.Ports)
	}
}

// TestNetworkHostGatewayIPv6 reaches a host server listening on ::1 alone,
// as one bound to localhost by Node 17 or later does, through
// host-gateway.
func TestNetworkHostGatewayIPv6(t *testing.T) {
	parallel(t)
	runwhp(t)
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("the host has no IPv6 loopback")
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("six\n")) }))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	r := run(t, "--add-host", hostGateway, alpine, "wget", "-q", "-T", "5", "-O-", "http://host.docker.internal:"+port+"/")
	expect(t, r, "six\n", 0)
}

// TestUserNetworkSubnet makes a network on a subnet, gateway, range and
// auxiliary address given, as Docker's default IPAM does, and refuses
// what Docker refuses, in its words.
func TestUserNetworkSubnet(t *testing.T) {
	parallel(t)
	s := testSubnet()
	nw := newNetworkWith(t, "--subnet", s+"0/24", "--gateway", s+"254", "--ip-range", s+"128/25", "--aux-address", "r="+s+"128")
	j := inspectNet(t, nw)
	if c := j.IPAM.Config; len(c) != 1 || c[0].Subnet != s+"0/24" || c[0].Gateway != s+"254" || c[0].IPRange != s+"128/25" || c[0].AuxiliaryAddresses["r"] != s+"128" {
		t.Errorf("inspect: %+v", j.IPAM)
	}
	// From the range, past the auxiliary address; --ip anywhere in the
	// subnet but on what the network keeps.
	x := serving(t, "--network", nw)
	y := serving(t, "--network", nw, "--ip", s+"7")
	waitServing(t, nw, x)
	waitServing(t, nw, y)
	if st := networksOf(t, x).Networks[nw]; st.IPAddress != s+"129" || st.Gateway != s+"254" {
		t.Errorf("x on the network: %+v", st)
	}
	r := run(t, "--network", nw, alpine, "sh", "-c", "nc -w 2 "+y+" 5000 </dev/null; ip route | grep default")
	expect(t, r, y+"\ndefault via "+s+"254 dev eth0 \n", 0)
	for _, ip := range []string{s + "128", s + "254", s + "255"} {
		if r := run(t, "--network", nw, "--ip", ip, alpine, "true"); r.code != 125 || !strings.Contains(strings.ToLower(r.stderr), "already in use") {
			t.Errorf("--ip %s: %+v", ip, r)
		}
	}

	for args, want := range map[string]string{
		"--subnet " + s + "0/25":                                  "invalid pool request: Pool overlaps with other one on this address space",
		"--subnet " + s + "1/24":                                  "invalid subnet " + s + "1/24: it should be " + s + "0/24",
		"--gateway " + s + "1":                                    "every ip-range or gateway must have a corresponding subnet",
		"--subnet 10.143.0.0/24 --gateway 10.143.0.0":             "failed to allocate gateway (10.143.0.0): Address already in use",
		"--subnet 10.143.0.0/24 --ip-range 10.143.1.0/28":         "no matching subnet for range 10.143.1.0/28",
		"--subnet 10.143.0.0/24 --subnet 10.144.0.0/24":           "bridge driver doesn't support multiple subnets",
		"-o com.docker.network.driver.mtu=abc":                    "failed to parse com.docker.network.driver.mtu value: abc",
		"-o com.docker.network.bridge.enable_ip_masquerade=false": "enable_ip_masquerade=false is not supported",
	} {
		if r := cli(t, append(append([]string{"network", "create"}, strings.Fields(args)...), "e2e-refused")...); r.code != 1 || !strings.Contains(r.stderr, want) {
			t.Errorf("network create %s: %+v, want %q", args, r, want)
			cli(t, "network", "rm", "e2e-refused")
		}
	}
}

// TestUserNetworkInternal runs containers on an internal network: they
// reach each other, and nothing beyond, the host neither, nor names but
// theirs; publish nothing; and a second network that is not internal
// gives them the rest back.
func TestUserNetworkInternal(t *testing.T) {
	parallel(t)
	in := newNetworkWith(t, "--internal")
	out := newNetwork(t)
	if j := inspectNet(t, in); !j.Internal {
		t.Errorf("inspect: not internal")
	}
	x := serving(t, "--network", in)
	waitServing(t, in, x)
	if st := networksOf(t, x).Networks[in]; st.Gateway != "" || st.IPAddress == "" {
		t.Errorf("x on the internal network: %+v", st)
	}
	port := hostServer(t, []byte("host\n"))
	probe := "nc -w 2 " + x + " 5000 </dev/null; ip route | grep -q default || echo no route; " +
		"wget -q -T 3 -O- http://host.docker.internal:" + port + "/ 2>/dev/null || echo no host"
	// busybox's nslookup asks A and AAAA, and each fails.
	r := run(t, "--network", in, "--add-host", hostGateway, alpine, "sh", "-c", probe+"; nslookup example.com 2>&1 | grep -o SERVFAIL | sort -u")
	expect(t, r, x+"\nno route\nno host\nSERVFAIL\n", 0)
	r = run(t, "--network", in, "--network", out, "--add-host", hostGateway, alpine, "sh", "-c", probe)
	expect(t, r, x+"\nhost\n", 0)

	// Ports of a container on internal networks alone are published
	// nowhere, as Docker's are not.
	name := newName(t)
	detached(t, "--name", name, "--network", in, "-p", "80", alpine, "sleep", "600")
	if r := cli(t, "port", name); r.code != 0 || r.stdout != "" {
		t.Errorf("port of an internal container: %+v", r)
	}
}

// TestUserNetworkOptions honours the bridge options runwhp can: the MTU,
// the interface's prefix, where ports given no address listen, and peers
// kept apart.
func TestUserNetworkOptions(t *testing.T) {
	parallel(t)
	nw := newNetworkWith(t, "-o", "com.docker.network.driver.mtu=1400", "-o", "com.docker.network.container_iface_prefix=lan",
		"-o", "com.docker.network.bridge.host_binding_ipv4=127.0.0.2")
	if j := inspectNet(t, nw); j.Options["com.docker.network.driver.mtu"] != "1400" {
		t.Errorf("inspect's options: %v", j.Options)
	}
	name := newName(t)
	detached(t, "--name", name, "--network", nw, "-p", "80", alpine, "sh", "-c", "exec nc -lk -p 80 -e echo bound")
	out := cli(t, "port", name, "80").stdout
	if !strings.HasPrefix(out, "127.0.0.2:") || strings.Count(out, "\n") != 1 {
		t.Errorf("port 80 on host_binding_ipv4: %q", out)
	} else if got := tcpBody(t, firstAddr(out)); got != "bound\n" {
		t.Errorf("%s served %q", firstAddr(out), got)
	}
	r := run(t, "--network", nw, alpine, "sh", "-c", "ls /sys/class/net; cat /sys/class/net/lan0/mtu")
	expect(t, r, "lan0\nlo\n1400\n", 0)

	apart := newNetworkWith(t, "-o", "com.docker.network.bridge.enable_icc=false")
	y := serving(t, "--network", apart)
	r = run(t, "--network", apart, alpine, "sh", "-c",
		"for i in $(seq 50); do nslookup "+y+" >/dev/null 2>&1 && break; sleep 0.2; done && echo named; nc -w 2 "+y+" 5000 </dev/null || echo no connection")
	expect(t, r, "named\nno connection\n", 0)
}
