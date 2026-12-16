package netswitch

import (
	"testing"
	"time"
)

// Two guests on a dual-stack network reach each other over IPv6, at their
// addresses and at their link-local ones, through the router's answers to
// their neighbour solicitations; and over IPv4 still.
func TestTwoGuestsIPv6(t *testing.T) {
	a, b := twoGuestsOn(t, dualStack)
	start := time.Now()
	transferTo(t, a, b, b.ip6, 20<<20)
	transferTo(t, b, a, a.ip6, 20<<20)
	t.Logf("40 MB over IPv6 in %v; %s; %s", time.Since(start), a.router.Stats(), a.sender.Stats())
	transferTo(t, a, b, linkLocal(b.peer.MAC), 1<<20)
	transfer(t, a, b, 1<<20)
	udpBetween(t, a, b, a.ip6, b.ip6)
	if a.router.toPeers.Load() == 0 || b.router.fromPeers.Load() == 0 || a.router.answered.Load() < 2 || b.router.answered.Load() < 1 {
		t.Errorf("frames went another way: %s / %s", a.router.Stats(), b.router.Stats())
	}
}

// On a network without IPv4, the guests' MACs follow from their IPv6
// addresses, and they reach each other over IPv6.
func TestTwoGuestsIPv6Only(t *testing.T) {
	a, b := twoGuestsOn(t, onlyIPv6)
	if a.peer.MAC != MAC(self6) || a.peer.IP.IsValid() {
		t.Fatalf("peer %+v", a.peer)
	}
	transferTo(t, a, b, b.ip6, 5<<20)
	transferTo(t, b, a, a.ip6, 5<<20)
	udpBetween(t, b, a, b.ip6, a.ip6)
	if a.router.toPeers.Load() == 0 || b.router.fromPeers.Load() == 0 {
		t.Errorf("frames went another way: %s / %s", a.router.Stats(), b.router.Stats())
	}
}
