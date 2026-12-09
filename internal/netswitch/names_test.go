package netswitch

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
)

// The first of a guest's networks that knows a name answers; addresses and
// names nobody knows go to the host's resolver, as do AAAA lookups.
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
	if _, err := n.LookupNetIP(ctx, "ip6", "x"); err == nil {
		t.Error("x resolved for ip6")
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
