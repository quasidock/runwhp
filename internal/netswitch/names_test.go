package netswitch

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
)

// multiNames is a NameDirectory with any number of addresses to a name.
type multiNames map[string][]netip.Addr

func (n multiNames) Resolve(name string) []netip.Addr { return n[name] }
func (n multiNames) NameOf(netip.Addr) (string, bool) { return "", false }

// The first of a guest's networks that knows a name answers, with its
// addresses of the family asked for, or none; addresses and names nobody
// knows go to the host's resolver.
func TestNames(t *testing.T) {
	first := names{"x": netip.MustParseAddr("172.18.0.2")}
	second := names{"x": netip.MustParseAddr("172.19.0.2"), "y": netip.MustParseAddr("172.19.0.3")}
	n := &Names{Networks: []NameDirectory{first, second}, Next: failResolver{}}
	ctx := context.Background()
	for name, want := range map[string]string{"x": "172.18.0.2", "X.": "172.18.0.2", "y": "172.19.0.3"} {
		got, err := n.LookupNetIP(ctx, "ip4", name)
		if err != nil || len(got) != 1 || got[0].String() != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := n.LookupNetIP(ctx, "ip4", "z"); err == nil {
		t.Error("z resolved")
	}
	if got, err := n.LookupNetIP(ctx, "ip6", "x"); err != nil || len(got) != 0 {
		t.Errorf("x for ip6: %v %v", got, err)
	}
	d4, d6 := netip.MustParseAddr("172.20.0.2"), netip.MustParseAddr("fd00::2")
	dual := &Names{Networks: []NameDirectory{multiNames{"d": {d4, d6}, "s": {d6}}}, Next: failResolver{}}
	for _, c := range []struct {
		network, name string
		want          []netip.Addr
	}{
		{"ip4", "d", []netip.Addr{d4}},
		{"ip6", "d", []netip.Addr{d6}},
		{"ip", "d", []netip.Addr{d4, d6}},
		{"ip4", "s", nil},
		{"ip6", "s", []netip.Addr{d6}},
	} {
		got, err := dual.LookupNetIP(ctx, c.network, c.name)
		if err != nil || len(got) != len(c.want) || len(got) > 0 && (got[0] != c.want[0] || got[len(got)-1] != c.want[len(c.want)-1]) {
			t.Errorf("%s for %s: %v %v", c.name, c.network, got, err)
		}
	}
	if got, err := n.LookupAddr(ctx, "172.19.0.3"); err != nil || len(got) != 1 || got[0] != "y.net." {
		t.Errorf("PTR: %v %v", got, err)
	}
	if _, err := n.LookupAddr(ctx, "1.2.3.4"); err == nil {
		t.Error("1.2.3.4 named")
	}

	// Without Next, as on internal networks alone, the guests' names
	// still, and everything else fails, but not as a name that does not
	// exist: DNS answers SERVFAIL, as Docker's does.
	internal := &Names{Networks: []NameDirectory{first}}
	if got, err := internal.LookupNetIP(ctx, "ip4", "x"); err != nil || len(got) != 1 {
		t.Errorf("x on an internal network: %v %v", got, err)
	}
	_, err := internal.LookupNetIP(ctx, "ip4", "example.com")
	var de *net.DNSError
	if err == nil || errors.As(err, &de) && de.IsNotFound {
		t.Errorf("example.com on an internal network: %v", err)
	}
	if _, err := internal.LookupAddr(ctx, "1.2.3.4"); err == nil {
		t.Error("1.2.3.4 named on an internal network")
	}
}

// A guest's names change as it joins and leaves networks, while they are
// answered: run with -race.
func TestNamesSet(t *testing.T) {
	first := names{"x": netip.MustParseAddr("172.18.0.2")}
	second := names{"y": netip.MustParseAddr("172.19.0.3")}
	n := &Names{Networks: []NameDirectory{first}, Next: failResolver{}}
	ctx := context.Background()
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			n.LookupNetIP(ctx, "ip4", "y")
			n.LookupAddr(ctx, "172.18.0.2")
		}
	})
	for range 100 {
		n.Set([]NameDirectory{first, second}, failResolver{})
		n.Set([]NameDirectory{first}, nil)
	}
	n.Set([]NameDirectory{second}, failResolver{})
	close(done)
	wg.Wait()
	if got, err := n.LookupNetIP(ctx, "ip4", "y"); err != nil || len(got) != 1 {
		t.Errorf("y after joining its network: %v %v", got, err)
	}
	if _, err := n.LookupNetIP(ctx, "ip4", "x"); err == nil {
		t.Error("x after leaving its network")
	}
}

// A link answers its alias with what its name answers on the network, for
// the guest that has it alone; an alias whose name answers nothing, or
// whose name is on another network, is any other name.
func TestLinked(t *testing.T) {
	db, other := netip.MustParseAddr("172.22.0.2"), netip.MustParseAddr("172.22.0.9")
	net1 := multiNames{"i54db": {db}, "taken": {other}}
	net2 := multiNames{"i54far": {netip.MustParseAddr("172.23.0.2")}}
	links := LinkMap([]string{"i54db:dbal", "nosuch:x", "i54far:far", "nosuch:taken", "i54db"})
	n := &Names{Networks: []NameDirectory{Linked{net1, links}, net2}, Next: failResolver{}}
	plain := &Names{Networks: []NameDirectory{net1, net2}, Next: failResolver{}}
	ctx := context.Background()
	for name, want := range map[string]netip.Addr{"dbal": db, "DBAL.": db, "i54db": db, "taken": other} {
		if got, err := n.LookupNetIP(ctx, "ip", name); err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	for _, name := range []string{"x", "far"} {
		if got, err := n.LookupNetIP(ctx, "ip", name); err == nil {
			t.Errorf("%s resolved: %v", name, got)
		}
	}
	if got, err := plain.LookupNetIP(ctx, "ip", "dbal"); err == nil {
		t.Errorf("dbal resolved without the link: %v", got)
	}
	if LinkMap(nil) != nil {
		t.Error("LinkMap(nil) is not nil")
	}
}
