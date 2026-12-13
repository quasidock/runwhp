//go:build windows

package vmm

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
)

// fakeBus is a guest's PCI bus as a devicePlugger: devices go in free
// slots from 3 on.
type fakeBus struct {
	mu      sync.Mutex
	devs    map[virtio.Device]vm.PCIAddress
	removed []vm.PCIAddress
	fail    error
}

func newFakeBus(boot []virtio.Device) *fakeBus {
	b := &fakeBus{devs: map[virtio.Device]vm.PCIAddress{}}
	for i, d := range boot {
		b.devs[d] = vm.PCIAddress{Slot: 1, Function: i}
	}
	return b
}

func (b *fakeBus) AddDevice(d virtio.Device) (vm.PCIAddress, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return vm.PCIAddress{}, b.fail
	}
	for slot := 3; ; slot++ {
		a := vm.PCIAddress{Slot: slot}
		taken := false
		for _, x := range b.devs {
			taken = taken || x == a
		}
		if !taken {
			b.devs[d] = a
			return a, nil
		}
	}
}

func (b *fakeBus) RemoveDevice(a vm.PCIAddress) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for d, x := range b.devs {
		if x == a {
			delete(b.devs, d)
		}
	}
	b.removed = append(b.removed, a)
	return nil
}

func (b *fakeBus) Address(d virtio.Device) (vm.PCIAddress, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, ok := b.devs[d]
	return a, ok
}

// fakeInit answers network changes as init would, keeping what it was
// asked; answer, if set, answers instead.
type fakeInit struct {
	asked  []guestspec.NetworkChange
	answer func(context.Context, *guestspec.NetworkChange) (*guestspec.NetworkChange, error)
}

func (f *fakeInit) ask(ctx context.Context, c *guestspec.NetworkChange) (*guestspec.NetworkChange, error) {
	f.asked = append(f.asked, *c)
	if f.answer != nil {
		return f.answer(ctx, c)
	}
	reply := &guestspec.NetworkChange{Seq: c.Seq}
	if c.Add != nil {
		reply.Name, reply.Present = c.Add.Name, true
	}
	return reply, nil
}

func (f *fakeInit) last() guestspec.NetworkChange { return f.asked[len(f.asked)-1] }

// liveNetworks makes networks a, internal and z, and a container on z that
// publishes a port.
func liveNetworks(t *testing.T) (root string, st *network.Store, nets map[string]*network.Network, n *guestNetwork, bus *fakeBus) {
	t.Helper()
	root = t.TempDir()
	st = network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	nets = map[string]*network.Network{}
	for _, name := range []string{"zz", "aa", "int"} {
		nw, err := st.CreateWith(name, network.CreateOptions{Internal: name == "int"})
		if err != nil {
			t.Fatal(err)
		}
		nets[name] = nw
	}
	cfg := &container.Config{ID: container.NewID(), Hostname: "h", Network: true, NetworkMode: "zz",
		Publish:  []netstack.Port{{Host: netip.MustParseAddrPort("127.0.0.1:0"), Guest: 80}},
		Networks: []container.Attachment{{Network: nets["zz"].ID, Name: "zz"}}}
	n, err := openNetwork(root, cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.close(t.Logf) })
	return root, st, nets, n, newFakeBus(n.devices())
}

func attach(nw *network.Network) container.Attachment {
	return container.Attachment{Network: nw.ID, Name: nw.Name}
}

func endpoints(t *testing.T, st *network.Store, nw *network.Network) int {
	t.Helper()
	eps, err := st.Endpoints(nw.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(eps)
}

// Joining a network that sorts first moves the default route, the embedded
// DNS server's upstream and the published ports to it; the new interface is
// the lowest eth free. Leaving it moves them back; leaving the last network
// takes the route and the ports away, and joining again brings them back.
func TestConnectLive(t *testing.T) {
	_, st, nets, n, bus := liveNetworks(t)
	in := &fakeInit{}
	ctx := context.Background()
	port := n.published()[0].Host.Port()
	zStack := n.nics[0].stack

	if err := n.connect(ctx, attach(nets["aa"]), bus, in.ask); err != nil {
		t.Fatal(err)
	}
	c := in.last()
	if c.Add == nil || c.Add.Name != "eth1" || c.Add.PCI != "0000:00:03.0" || c.Add.Gateway != "" || !strings.HasPrefix(c.Add.Address, "172.19.0.") {
		t.Errorf("add %+v", c.Add)
	}
	aLease := n.leases[0]
	if want := (&guestspec.Route{MAC: c.Add.MAC, Gateway: aLease.Net.Gateway.String()}); !reflect.DeepEqual(c.Route, want) || c.Embedded != want.Gateway {
		t.Errorf("route %+v, embedded %q; want %+v", c.Route, c.Embedded, want)
	}
	if n.primary != 0 || n.nics[0].name != "eth1" || n.nics[1].name != "eth0" || len(n.specs) != 2 || n.specs[0].Gateway == "" || n.specs[1].Gateway != "" {
		t.Errorf("after connect: primary %d, specs %+v", n.primary, n.specs)
	}
	if got := n.published(); len(got) != 1 || got[0].Host.Port() != port || n.user.pub.Target() != n.nics[0].stack {
		t.Errorf("ports %v, through %p, not a's", got, n.user.pub.Target())
	}
	if endpoints(t, st, nets["aa"]) != 1 {
		t.Error("no endpoint on a")
	}

	// An internal network moves nothing.
	if err := n.connect(ctx, attach(nets["int"]), bus, in.ask); err != nil {
		t.Fatal(err)
	}
	if c := in.last(); c.Route != nil || c.Embedded != "" || c.Add.Name != "eth2" {
		t.Errorf("internal: route %+v, embedded %q, name %q", c.Route, c.Embedded, c.Add.Name)
	}
	if n.primary != 0 {
		t.Errorf("internal: primary %d", n.primary)
	}

	// Leaving a moves them back to z, a's interface's name freed.
	if err := n.disconnect(ctx, nets["aa"].ID, "aa", bus, in.ask); err != nil {
		t.Fatal(err)
	}
	c = in.last()
	if c.Remove == nil || c.Remove.Name != "eth1" || c.Remove.PCI != "0000:00:03.0" || c.Route == nil || c.Route.MAC != n.specs[1].MAC {
		t.Errorf("remove %+v, route %+v", c.Remove, c.Route)
	}
	if n.user.pub.Target() != zStack || endpoints(t, st, nets["aa"]) != 0 || len(bus.removed) != 1 {
		t.Errorf("after disconnect: target %p, %d endpoints on a, removed %v", n.user.pub.Target(), endpoints(t, st, nets["aa"]), bus.removed)
	}
	if err := n.connect(ctx, attach(nets["aa"]), bus, in.ask); err != nil {
		t.Fatal(err)
	}
	if c := in.last(); c.Add.Name != "eth1" {
		t.Errorf("a again: %q, not the freed eth1", c.Add.Name)
	}

	// Off every network that reaches beyond: no route, no ports.
	for _, name := range []string{"aa", "zz"} {
		if err := n.disconnect(ctx, nets[name].ID, name, bus, in.ask); err != nil {
			t.Fatal(err)
		}
	}
	if c := in.last(); c.Route == nil || c.Route.Gateway != "" {
		t.Errorf("off the last: route %+v", c.Route)
	}
	if n.primary != -1 || len(n.published()) != 0 {
		t.Errorf("internal alone: primary %d, ports %v", n.primary, n.published())
	}
	if err := n.disconnect(ctx, nets["int"].ID, "int", bus, in.ask); err != nil {
		t.Fatal(err)
	}
	if len(n.nics) != 0 {
		t.Errorf("%d devices left", len(n.nics))
	}
	if err := n.disconnect(ctx, nets["int"].ID, "int", bus, in.ask); err == nil || !strings.Contains(err.Error(), "is not connected to network int") {
		t.Errorf("leaving again: %v", err)
	}
	// Joining again publishes the ports again: a random port at a port
	// the system gives anew.
	if err := n.connect(ctx, attach(nets["zz"]), bus, in.ask); err != nil {
		t.Fatal(err)
	}
	if c := in.last(); c.Add.Name != "eth0" || c.Route == nil || c.Embedded == "" {
		t.Errorf("z again: %+v", c)
	}
	if got := n.published(); len(got) != 1 || got[0].Host.Port() == 0 {
		t.Errorf("ports again: %v", got)
	}
}

// A connect that fails undoes what it did: the device leaves the bus if the
// guest let go of it, or stays if it may hold it, and the lease is given
// back either way.
func TestConnectRollback(t *testing.T) {
	_, st, nets, n, bus := liveNetworks(t)
	ctx := context.Background()

	bus.fail = errors.New("no slot")
	if err := n.connect(ctx, attach(nets["aa"]), bus, (&fakeInit{}).ask); err == nil || !strings.Contains(err.Error(), "no slot") {
		t.Errorf("plug failure: %v", err)
	}
	bus.fail = nil
	check := func(what string, removed int) {
		t.Helper()
		if endpoints(t, st, nets["aa"]) != 0 || len(n.nics) != 1 || n.pending != nil || len(bus.removed) != removed {
			t.Errorf("%s: %d endpoints, %d devices, pending %v, removed %v", what, endpoints(t, st, nets["aa"]), len(n.nics), n.pending, bus.removed)
		}
		if n.primary != 0 || n.user.pub.Target() != n.nics[0].stack {
			t.Errorf("%s: primary %d moved", what, n.primary)
		}
	}
	check("plug failure", 0)

	gone := &fakeInit{answer: func(_ context.Context, c *guestspec.NetworkChange) (*guestspec.NetworkChange, error) {
		return &guestspec.NetworkChange{Seq: c.Seq, Error: "no network interface appeared"}, nil
	}}
	if err := n.connect(ctx, attach(nets["aa"]), bus, gone.ask); err == nil || !strings.Contains(err.Error(), "no network interface appeared") {
		t.Errorf("guest error: %v", err)
	}
	check("guest error", 1)

	held := &fakeInit{answer: func(_ context.Context, c *guestspec.NetworkChange) (*guestspec.NetworkChange, error) {
		return &guestspec.NetworkChange{Seq: c.Seq, Error: "eth1 is the device at 0000:00:05.0", Present: true}, nil
	}}
	if err := n.connect(ctx, attach(nets["aa"]), bus, held.ask); err == nil {
		t.Error("guest error with the device held: no error")
	}
	check("device held", 1)

	timeout := &fakeInit{answer: func(context.Context, *guestspec.NetworkChange) (*guestspec.NetworkChange, error) {
		return nil, context.DeadlineExceeded
	}}
	if err := n.connect(ctx, attach(nets["aa"]), bus, timeout.ask); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: %v", err)
	}
	check("timeout", 1)

	// A disconnect init fails changes nothing.
	if err := n.disconnect(ctx, nets["zz"].ID, "zz", bus, held.ask); err == nil {
		t.Error("disconnect failure: no error")
	}
	if len(n.nics) != 1 || endpoints(t, st, nets["zz"]) != 1 {
		t.Errorf("a failed disconnect changed things: %d devices", len(n.nics))
	}
}

// A guest that stops while a change is under way: the change finds it
// stopped, and leaves nothing behind.
func TestConnectDuringClose(t *testing.T) {
	_, st, nets, n, bus := liveNetworks(t)
	in := &fakeInit{answer: func(_ context.Context, c *guestspec.NetworkChange) (*guestspec.NetworkChange, error) {
		n.close(t.Logf)
		return &guestspec.NetworkChange{Seq: c.Seq, Name: c.Add.Name, Present: true}, nil
	}}
	if err := n.connect(context.Background(), attach(nets["aa"]), bus, in.ask); !errors.Is(err, errNetworkStopped) {
		t.Errorf("connect: %v", err)
	}
	if endpoints(t, st, nets["aa"]) != 0 || endpoints(t, st, nets["zz"]) != 0 {
		t.Error("leases kept")
	}
	if err := n.connect(context.Background(), attach(nets["aa"]), bus, in.ask); !errors.Is(err, errNetworkStopped) {
		t.Errorf("connect after close: %v", err)
	}
}

// A guest on the default network, or none, cannot change networks as it
// runs.
func TestConnectNotLive(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	nw, err := st.Create("aa")
	if err != nil {
		t.Fatal(err)
	}
	n, err := openNetwork(root, &container.Config{Network: true}, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close(t.Logf)
	if err := n.connect(context.Background(), attach(nw), newFakeBus(nil), (&fakeInit{}).ask); !errors.Is(err, errNoLiveNetworks) {
		t.Errorf("default network: %v", err)
	}
}

func TestNextInterface(t *testing.T) {
	for _, tt := range []struct {
		prefix string
		used   []string
		want   string
	}{
		{"eth", nil, "eth0"},
		{"eth", []string{"eth0", "eth1"}, "eth2"},
		{"eth", []string{"eth0", "eth2"}, "eth1"},
		{"foo", []string{"eth0", "foo0"}, "foo1"},
	} {
		if got := nextInterface(tt.prefix, tt.used); got != tt.want {
			t.Errorf("%s %q: %s, want %s", tt.prefix, tt.used, got, tt.want)
		}
	}
}
