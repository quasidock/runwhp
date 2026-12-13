//go:build windows

package vmm

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/vm"
)

// The default network: one device, at 10.0.2.15 behind 10.0.2.2, with DNS
// at 10.0.2.3; a guest serving files gets the resolv.conf but no device.
func TestOpenDefaultNetwork(t *testing.T) {
	cfg := &container.Config{Network: true}
	n, err := openNetwork(t.TempDir(), cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close(t.Logf)
	want := []guestspec.Network{{MAC: "02:00:00:00:00:0f", Address: "10.0.2.15/24", Gateway: "10.0.2.2", MTU: 65520}}
	if !reflect.DeepEqual(n.specs, want) || len(n.devices()) != 1 {
		t.Errorf("specs %+v, %d devices", n.specs, len(n.devices()))
	}
	if n.resolv == nil || !reflect.DeepEqual(n.resolv.Nameservers, []string{"10.0.2.3"}) || len(n.resolv.Options) != 0 || n.hostnameAddrs != nil {
		t.Errorf("resolv %+v, hostname addresses %q", n.resolv, n.hostnameAddrs)
	}

	files, err := openNetwork(t.TempDir(), cfg, false, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if len(files.specs) != 0 || len(files.devices()) != 0 || files.resolv == nil {
		t.Errorf("without devices: %+v", files)
	}

	none, err := openNetwork(t.TempDir(), &container.Config{}, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if len(none.specs) != 0 || len(none.devices()) != 0 || none.resolv != nil {
		t.Errorf("--network none: %+v", none)
	}
	if rx, tx := none.traffic(); rx != 0 || tx != 0 {
		t.Errorf("traffic %d %d", rx, tx)
	}
}

// A container on two user-defined networks: a device each, by name, the
// first with the default route; DNS at its gateway; the hostname at both
// addresses; leases held until close.
func TestOpenUserNetworks(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	a, err := st.Create("alpha")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.Create("beta")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &container.Config{ID: container.NewID(), Hostname: "h", Network: true, NetworkMode: "beta",
		Networks: []container.Attachment{{Network: a.ID, Name: "alpha", IPv4: "172.18.0.9"}, {Network: b.ID, Name: "beta", Aliases: []string{"db"}}}}
	n, err := openNetwork(root, cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	want := []guestspec.Network{
		{MAC: "02:42:ac:12:00:09", Address: "172.18.0.9/16", Gateway: "172.18.0.1", MTU: 65520},
		{MAC: "02:42:ac:13:00:02", Address: "172.19.0.2/16", MTU: 65520},
	}
	if !reflect.DeepEqual(n.specs, want) || len(n.devices()) != 2 {
		t.Errorf("specs %+v", n.specs)
	}
	if !reflect.DeepEqual(n.resolv, &guestspec.Resolv{Nameservers: []string{"172.18.0.1"}, Embedded: "172.18.0.1", Options: []string{"ndots:0"}}) ||
		!reflect.DeepEqual(n.hostnameAddrs, []string{"172.18.0.9", "172.19.0.2"}) {
		t.Errorf("resolv %+v, hostname addresses %q", n.resolv, n.hostnameAddrs)
	}
	if eps, _ := st.Endpoints(b.ID); len(eps) != 1 || eps[0].Aliases[0] != "db" || eps[0].Hostname != "h" {
		t.Errorf("endpoints %+v", eps)
	}
	// The same address again is refused while the lease is held.
	other := &container.Config{ID: container.NewID(), Network: true, Networks: []container.Attachment{{Network: a.ID, Name: "alpha", IPv4: "172.18.0.9"}}}
	if _, err := openNetwork(root, other, true, false, t.Logf); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Errorf("a taken address: %v", err)
	}
	files, err := openNetwork(root, cfg, false, false, t.Logf)
	if err != nil || len(files.devices()) != 0 || files.resolv.Nameservers[0] != "172.18.0.1" || files.resolv.Embedded != "172.18.0.1" || files.hostnameAddrs != nil {
		t.Errorf("without devices: %+v %v", files, err)
	}
	n.close(t.Logf)
	if eps, _ := st.Endpoints(a.ID); len(eps) != 0 {
		t.Errorf("leases kept after close: %+v", eps)
	}
	// A network removed meanwhile fails the boot, as Docker's start does.
	st.Remove("beta")
	if _, err := openNetwork(root, cfg, true, false, t.Logf); err == nil || err.Error() != "failed to set up container networking: network beta not found" {
		t.Errorf("a removed network: %v", err)
	}
	if eps, _ := st.Endpoints(a.ID); len(eps) != 0 {
		t.Errorf("a failed boot kept a lease: %+v", eps)
	}
}

// On an internal network and another, the other has the default route and
// the ports; on internal networks alone, none has.
func TestOpenInternalNetworks(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	in, err := st.CreateWith("inside", network.CreateOptions{Internal: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := st.Create("outside")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &container.Config{ID: container.NewID(), Hostname: "h", Network: true, NetworkMode: "inside",
		Publish:  []netstack.Port{{Host: netip.MustParseAddrPort("127.0.0.1:0"), Guest: 80}},
		Networks: []container.Attachment{{Network: in.ID, Name: "inside"}, {Network: out.ID, Name: "outside"}}}
	n, err := openNetwork(root, cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if n.primary != 1 || n.specs[0].Gateway != "" || n.specs[1].Gateway != "172.19.0.1" || len(n.published()) != 1 || n.published()[0].Host.Port() == 0 {
		t.Errorf("primary %d, specs %+v, published %v", n.primary, n.specs, n.published())
	}
	n.close(t.Logf)

	cfg.Networks = cfg.Networks[:1]
	n, err = openNetwork(root, cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close(t.Logf)
	if n.primary != -1 || n.specs[0].Gateway != "" || len(n.published()) != 0 {
		t.Errorf("internal alone: primary %d, specs %+v, published %v", n.primary, n.specs, n.published())
	}
}

// A port another holds fails a boot; as the container is created, it waits
// for the start, which publishes it once it is free, or fails while it is
// not.
func TestDeferredPorts(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	nw, err := st.Create("front")
	if err != nil {
		t.Fatal(err)
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	addr := netip.MustParseAddrPort(held.Addr().String())
	cfg := &container.Config{ID: container.NewID(), Hostname: "h", Network: true, NetworkMode: "front",
		Publish:  []netstack.Port{{Host: addr, Guest: 80}},
		Networks: []container.Attachment{{Network: nw.ID, Name: "front"}}}
	if _, err := openNetwork(root, cfg, true, false, t.Logf); !errors.Is(err, windows.WSAEADDRINUSE) {
		t.Fatalf("booting: %v", err)
	}
	n, err := openNetwork(root, cfg, true, true, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close(t.Logf)
	if len(n.published()) != 0 {
		t.Errorf("published as created: %v", n.published())
	}
	if did, err := n.publishDeferred(); did || !errors.Is(err, windows.WSAEADDRINUSE) {
		t.Errorf("start while held: %v, %v", did, err)
	}
	held.Close()
	if did, err := n.publishDeferred(); !did || err != nil {
		t.Fatalf("start: %v, %v", did, err)
	}
	if ps := n.published(); len(ps) != 1 || ps[0].Host != addr {
		t.Errorf("published %v, want %v", ps, addr)
	}
	if did, err := n.publishDeferred(); did || err != nil {
		t.Errorf("again: %v, %v", did, err)
	}
}

// A network's options reach the guest's spec: its MTU, and its interface's
// name, each prefix counted on its own.
func TestOpenNetworkOptions(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	var cfg = &container.Config{ID: container.NewID(), Hostname: "h", Network: true}
	for _, c := range []struct {
		name string
		opts map[string]string
	}{
		{"na", map[string]string{network.OptMTU: "1500", network.OptIfacePrefix: "lan"}},
		{"nb", nil},
		{"nc", map[string]string{network.OptIfacePrefix: "lan", network.OptICC: "false"}},
	} {
		nw, err := st.CreateWith(c.name, network.CreateOptions{Options: c.opts})
		if err != nil {
			t.Fatal(err)
		}
		cfg.Networks = append(cfg.Networks, container.Attachment{Network: nw.ID, Name: c.name})
	}
	cfg.NetworkMode = "na"
	n, err := openNetwork(root, cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close(t.Logf)
	var got []string
	for _, s := range n.specs {
		got = append(got, fmt.Sprintf("%s/%d", s.Name, s.MTU))
	}
	if want := "[lan0/1500 eth0/65520 lan1/65520]"; fmt.Sprint(got) != want {
		t.Errorf("specs %s, want %s", got, want)
	}
	if n.nics[0].router.Isolated || n.nics[1].router.Isolated || !n.nics[2].router.Isolated {
		t.Errorf("isolated routers wrong")
	}
}

// Each network takes a device; so does each layer, on a disk of its own.
func TestCheckDevicesNetworks(t *testing.T) {
	t.Setenv("RUNWHP_LAYER_DISK", "0")
	nets := make([]container.Attachment, 3)
	cfg := &container.Config{Network: true, Networks: nets, CPUs: 2, LayerFiles: make([]string, vm.MaxDevices(2)-7)}
	if err := CheckDevices(cfg, 0); err != nil {
		t.Errorf("layers that fit refused: %v", err)
	}
	cfg.LayerFiles = append(cfg.LayerFiles, "one more")
	if err := CheckDevices(cfg, 0); err == nil || !strings.Contains(err.Error(), "3 networks") {
		t.Errorf("one layer too many: %v", err)
	}
	cfg = &container.Config{Network: true, Networks: nets[:1], CPUs: 2, LayerFiles: make([]string, vm.MaxDevices(2)-5)}
	if err := CheckDevices(cfg, 0); err != nil {
		t.Errorf("one network: %v", err)
	}
}

// With a disk for each layer, an image of 127 layers, Docker's most, fits a
// guest with two vCPUs or more.
func TestCheckDevicesCPUs(t *testing.T) {
	t.Setenv("RUNWHP_LAYER_DISK", "0")
	for _, c := range []struct {
		cpus, layers int
		want         string // in the error
	}{
		{0, 95, ""}, {1, 95, ""}, {1, 96, "room for 100 with 1 vCPU"},
		{2, 127, ""}, {2, 128, ""}, {2, 129, "room for 133 with 2 vCPUs"},
		{4, 155, ""}, {4, 156, "room for 160 with 4 vCPUs"},
		{16, 183, ""}, {16, 184, "room for 188 with 16 vCPUs"},
		{64, 191, ""}, {64, 192, "room for 196 with 64 vCPUs"},
	} {
		cfg := &container.Config{Network: true, CPUs: c.cpus, LayerFiles: make([]string, c.layers)}
		err := CheckDevices(cfg, 0)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%d layers with %d vCPUs: %v", c.layers, c.cpus, err)
		}
	}
	if runtime.NumCPU() >= 2 {
		err := CheckDevices(&container.Config{Network: true, CPUs: 1, LayerFiles: make([]string, 127)}, 0)
		if err == nil || !strings.HasSuffix(err.Error(), "; --cpus 2 would make room") {
			t.Errorf("127 layers with one vCPU: %v", err)
		}
	}
}

// On one disk, the layers are one device however many there are, and the
// rest still count.
func TestCheckDevicesLayerDisk(t *testing.T) {
	t.Setenv("RUNWHP_LAYER_DISK", "")
	for _, layers := range []int{1, 127, MaxLayers} {
		cfg := &container.Config{Network: true, CPUs: 1, LayerFiles: make([]string, layers)}
		if err := CheckDevices(cfg, 0); err != nil {
			t.Errorf("%d layers with one vCPU: %v", layers, err)
		}
	}
	cfg := &container.Config{Network: true, CPUs: 16, LayerFiles: make([]string, MaxLayers+1)}
	if err := CheckDevices(cfg, 0); err == nil || err.Error() != "the image has 256 layers, and a guest takes at most 255" {
		t.Errorf("256 layers: %v", err)
	}
	// The emulators take one more.
	cfg = &container.Config{Network: true, CPUs: 16, LayerFiles: make([]string, MaxLayers), Emulator: `C:\emulators.ext4`}
	if err := CheckDevices(cfg, 0); err == nil || err.Error() != "the image has, with the emulators, 256 layers, and a guest takes at most 255" {
		t.Errorf("255 layers and the emulators: %v", err)
	}
	// The console, the vsock device, the balloon, the writable layer, the
	// network and the layers' disk: 6 of 100.
	cfg = &container.Config{Network: true, CPUs: 1, LayerFiles: make([]string, 127)}
	if err := CheckDevices(cfg, vm.MaxDevices(1)-6); err != nil {
		t.Errorf("volumes that fit refused: %v", err)
	}
	err := CheckDevices(cfg, vm.MaxDevices(1)-5)
	if err == nil || !strings.HasPrefix(err.Error(), "too many devices: the image's layers, the network, 95 volumes,") {
		t.Errorf("one volume too many: %v", err)
	}
}

// --dns, --dns-search and --dns-option make resolv.conf as Docker's does:
// on the default network as given; on a user-defined one, the embedded
// server with the search domains and the options, and ndots:0 after them
// unless they set ndots. A search domain of "." means none.
func TestResolvFromDNSFlags(t *testing.T) {
	cfg := &container.Config{DNS: []string{"192.0.2.53", "192.0.2.54"}, DNSSearch: []string{"corp.test", "ex.test"}, DNSOptions: []string{"timeout:1"}}
	if got, want := defaultResolv(cfg), (&guestspec.Resolv{Nameservers: cfg.DNS, Search: cfg.DNSSearch, Options: cfg.DNSOptions}); !reflect.DeepEqual(got, want) {
		t.Errorf("default network: %+v", got)
	}
	gw := netip.MustParseAddr("172.18.0.1")
	if got, want := userResolvFor(cfg, gw), (&guestspec.Resolv{Nameservers: []string{"172.18.0.1"}, Embedded: "172.18.0.1",
		Search: cfg.DNSSearch, Options: []string{"timeout:1", "ndots:0"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("user network: %+v", got)
	}
	ndots := &container.Config{DNSSearch: []string{"."}, DNSOptions: []string{"ndots:3"}}
	if got := userResolvFor(ndots, gw); got.Search != nil || !reflect.DeepEqual(got.Options, []string{"ndots:3"}) {
		t.Errorf("ndots given, search .: %+v", got)
	}
	if got := defaultResolv(ndots); !reflect.DeepEqual(got.Nameservers, []string{"10.0.2.3"}) || got.Search != nil {
		t.Errorf("default network, no servers, search .: %+v", got)
	}
}

// --dns's servers on a user-defined network are asked from the host: a
// loopback address is the host's, the gateway the host's loopback with
// host-gateway, and another container's address is left out.
func TestDNSUpstream(t *testing.T) {
	subnets := []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	cfg := &container.Config{DNS: []string{"192.0.2.53", "127.0.0.77", "10.0.2.2", "172.18.0.1", "172.18.0.9"}, HostGateway: true}
	got := dnsUpstream(cfg, subnets, logf)
	want := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53"), netip.MustParseAddrPort("127.0.0.77:53"),
		netip.MustParseAddrPort("127.0.0.1:53"), netip.MustParseAddrPort("127.0.0.1:53")}
	if !reflect.DeepEqual(got, want) || len(logged) != 1 || !strings.Contains(logged[0], "172.18.0.9") {
		t.Errorf("with host-gateway: %v, logged %q", got, logged)
	}
	logged = nil
	cfg.HostGateway = false
	if got := dnsUpstream(cfg, subnets, logf); len(got) != 2 || len(logged) != 3 {
		t.Errorf("without host-gateway: %v, logged %q", got, logged)
	}
}
