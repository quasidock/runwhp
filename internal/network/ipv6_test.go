package network

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/netswitch"
)

func TestULASubnets(t *testing.T) {
	// Docker's engine 79817109-... gave fd2b:e712:a82f::/48 and its /64s in
	// order, the global ID being bytes 3 to 7 of a hash of its ID.
	g := [5]byte{0x2b, 0xe7, 0x12, 0xa8, 0x2f}
	p := func(s string) netip.Prefix { return netip.MustParsePrefix(s) }
	for _, c := range []struct {
		taken []netip.Prefix
		want  string
	}{
		{nil, "fd2b:e712:a82f::/64"},
		{[]netip.Prefix{p("fd2b:e712:a82f::/64"), p("172.18.0.0/16")}, "fd2b:e712:a82f:1::/64"},
		{[]netip.Prefix{p("fd2b:e712:a82f::/64"), p("fd2b:e712:a82f:2::/64")}, "fd2b:e712:a82f:1::/64"},
		{[]netip.Prefix{p("fd2b:e712:a82f::/63")}, "fd2b:e712:a82f:2::/64"},
	} {
		if got, err := pickSubnet6(g, c.taken); err != nil || got.String() != c.want {
			t.Errorf("taken %v: %v %v, want %s", c.taken, got, err, c.want)
		}
	}
	if _, err := pickSubnet6(g, []netip.Prefix{p("fd2b:e712:a82f::/48")}); !errors.Is(err, ErrNoSubnet) {
		t.Errorf("all taken: %v", err)
	}
}

func TestPickAddress6(t *testing.T) {
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	n := &Network{Name: "n", IPv6: true, Subnet: netip.MustParsePrefix("172.18.0.0/16"), Gateway: a("172.18.0.1"),
		Subnet6: netip.MustParsePrefix("fd51::/64"), Gateway6: a("fd51::1")}
	if got, err := pickAddress6(n, netip.Addr{}, nil); err != nil || got != a("fd51::2") {
		t.Errorf("first: %v %v", got, err)
	}
	used := map[netip.Addr]bool{a("fd51::2"): true, a("172.18.0.2"): true}
	if got, err := pickAddress6(n, netip.Addr{}, used); err != nil || got != a("fd51::3") {
		t.Errorf("next: %v %v", got, err)
	}
	for ip, want := range map[string]string{
		"fd51::":   "already in use", // the subnet-router anycast address
		"fd51::1":  "already in use",
		"fd51::2":  "already in use",
		"fd52::5":  "no configured subnet contains IP address fd52::5",
		"10.0.0.1": "no configured subnet contains IP address 10.0.0.1",
	} {
		if _, err := pickAddress6(n, a(ip), used); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ip, err, want)
		}
	}
	// A range, a gateway in it and an aux address.
	r := &Network{Name: "r", IPv6: true, Subnet6: netip.MustParsePrefix("fd51:1:2:3::/64"), Gateway6: a("fd51:1:2:3::100"),
		IPRange6: netip.MustParsePrefix("fd51:1:2:3::100/120"), Aux: map[string]netip.Addr{"x": a("fd51:1:2:3::101")}}
	if got, err := pickAddress6(r, netip.Addr{}, nil); err != nil || got != a("fd51:1:2:3::102") {
		t.Errorf("ranged: %v %v", got, err)
	}
	if got, err := pickAddress6(r, a("fd51:1:2:3::7"), nil); err != nil || got != a("fd51:1:2:3::7") {
		t.Errorf("outside the range, asked for: %v %v", got, err)
	}
	if got := r.Dynamic6(); got != 256-2 {
		t.Errorf("dynamic in a /120 range: %d", got)
	}
	if got, want := n.Dynamic6(), ^uint64(0)-1; got != want || n.Reserved6() != 2 {
		t.Errorf("dynamic in a /64: %d, want %d; reserved %d", got, want, n.Reserved6())
	}
	if got := n.Dynamic(); got != 65534-1 {
		t.Errorf("IPv4 dynamic: %d", got)
	}
}

// On a network without IPv4, MACs come from the last 32 bits of the IPv6
// address, which no two endpoints may share.
func TestPickAddress6NoIPv4(t *testing.T) {
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	n := &Network{Name: "o", IPv6: true, NoIPv4: true, Subnet6: netip.MustParsePrefix("fd51::/64"), Gateway6: a("fd51::1")}
	used := map[netip.Addr]bool{a("fd51::1:0:2"): true}
	if got, err := pickAddress6(n, netip.Addr{}, used); err != nil || got != a("fd51::3") {
		t.Errorf("skipping fd51::2, whose MAC fd51::1:0:2 has: %v %v", got, err)
	}
	if _, err := pickAddress6(n, a("fd51::2"), used); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "last 32 bits are fd51::1:0:2's") {
		t.Errorf("asked for a clashing MAC: %v", err)
	}
	if _, err := pickAddress6(n, a("fd51::7:0:1"), used); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "last 32 bits are fd51::1's") {
		t.Errorf("asked for the gateway's MAC: %v", err)
	}
	if m := (Endpoint{IPv6: a("fd51::a:b")}).MAC(); m != [6]byte{2, 0x42, 0, 0x0a, 0, 0x0b} {
		t.Errorf("MAC of an IPv6-only endpoint: %v", netswitch.MACString(m))
	}
	if m := (Endpoint{IP: a("172.18.0.2"), IPv6: a("fd51::a:b")}).MAC(); m != netswitch.MAC(a("172.18.0.2")) {
		t.Errorf("MAC of a dual-stack endpoint: %v", netswitch.MACString(m))
	}
	if got := n.GatewayMAC(); got != netswitch.MAC(a("fd51::1")) {
		t.Errorf("gateway MAC: %v", got)
	}
}
