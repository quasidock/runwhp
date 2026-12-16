//go:build windows

package network

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Networks made with IPv6 get a /64 of the store's own unique local /48,
// in order, or the subnet given; their endpoints an address of each family
// they have.
func cid(c string) string { return strings.Repeat(c, 64) }

func TestCreateIPv6(t *testing.T) {
	s := testStore(t)
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	p := func(s string) netip.Prefix { return netip.MustParsePrefix(s) }

	d, err := s.CreateWith("dual", CreateOptions{IPv6: true})
	if err != nil {
		t.Fatal(err)
	}
	if !d.IPv6 || d.NoIPv4 || d.Subnet.String() != "172.18.0.0/16" || d.Subnet6.Bits() != 64 ||
		d.Subnet6.Addr().As16()[0] != 0xfd || d.Gateway6 != d.Subnet6.Addr().Next() || d.IPv6First {
		t.Errorf("dual: %+v", d)
	}
	data, err := os.ReadFile(filepath.Join(s.dir(), "ula"))
	if err != nil || len(strings.TrimSpace(string(data))) != 10 {
		t.Errorf("ula: %q %v", data, err)
	}
	o, err := s.CreateWith("only", CreateOptions{IPv6: true, NoIPv4: true, Subnet: p("172.30.52.0/24")})
	if err != nil {
		t.Fatal(err)
	}
	b := d.Subnet6.Addr().As16()
	b[7] = 1
	if o.Subnet.IsValid() || o.Gateway.IsValid() || o.Subnet6 != netip.PrefixFrom(netip.AddrFrom16(b), 64) || !o.IPv6First {
		t.Errorf("only, the IPv4 subnet dropped and the next /64: %+v", o)
	}
	g, err := s.CreateWith("given", CreateOptions{IPv6: true, Subnet6: p("fd51:1:2:3::/64"), Gateway6: a("fd51:1:2:3::99"),
		IPRange6: p("fd51:1:2:3::100/120")})
	if err != nil || g.Subnet6 != p("fd51:1:2:3::/64") || g.Gateway6 != a("fd51:1:2:3::99") || !g.IPv6First || g.Subnet.String() != "172.19.0.0/16" {
		t.Errorf("given: %+v %v", g, err)
	}
	if _, err := s.CreateWith("over", CreateOptions{IPv6: true, Subnet6: p("fd51:1:2::/56")}); err == nil ||
		err.Error() != "invalid pool request: Pool overlaps with other one on this address space" {
		t.Errorf("overlap: %v", err)
	}
	v4, err := s.CreateWith("v4", CreateOptions{Subnet6: p("fd51:9::/64")})
	if err != nil || v4.IPv6 || v4.Subnet6.IsValid() {
		t.Errorf("an IPv6 subnet without IPv6 is dropped: %+v %v", v4, err)
	}
	if got := s.Subnets(); len(got) != 6 {
		t.Errorf("Subnets: %v", got)
	}

	l := join(t, s, d, cid("1"), "")
	if l.IP.String() != "172.18.0.2" || l.IPv6 != d.Subnet6.Addr().Next().Next() {
		t.Errorf("dual lease: %+v", l.Endpoint)
	}
	l2, err := s.Join(cid("2"), "h", "pipe", []Request{{Network: g.ID, Name: g.Name, IP6: a("fd51:1:2:3::7")}})
	if err != nil || l2[0].IPv6 != a("fd51:1:2:3::7") {
		t.Errorf("asked for: %+v %v", l2, err)
	}
	lo := join(t, s, o, cid("3"), "")
	if lo.IP.IsValid() || !lo.IPv6.IsValid() || lo.MAC() != lo.Peer().MAC {
		t.Errorf("IPv6-only lease: %+v", lo.Endpoint)
	}
	if _, err := s.Join(cid("4"), "h", "pipe", []Request{{Network: v4.ID, Name: v4.Name, IP6: a("fd51::5")}}); err == nil ||
		err.Error() != "invalid config for network v4: invalid endpoint settings:\nno configured subnet contains IP address fd51::5" {
		t.Errorf("--ip6 on an IPv4 network: %v", err)
	}
	if _, err := s.Join(cid("5"), "h", "pipe", []Request{{Network: o.ID, Name: o.Name, IP: a("172.30.52.9")}}); err == nil ||
		!strings.Contains(err.Error(), "no configured subnet contains IP address 172.30.52.9") {
		t.Errorf("--ip on an IPv6-only network: %v", err)
	}
	eps, err := s.Endpoints(o.ID)
	if err != nil || len(eps) != 1 || eps[0].IPv6 != lo.IPv6 {
		t.Errorf("IPv6-only endpoints: %+v %v", eps, err)
	}

	dir := s.Directory(d, "other")
	dir.Refresh()
	if p, ok := dir.Lookup(l.IPv6); !ok || p.Container != cid("1") || p.IP != l.IP {
		t.Errorf("by IPv6 address: %+v %v", p, ok)
	}
	if p, ok := dir.LookupMAC(l.MAC()); !ok || p.Container != cid("1") {
		t.Errorf("by MAC: %+v %v", p, ok)
	}
	if got := dir.Resolve(cid("1")[:12]); len(got) != 2 || got[0] != l.IP || got[1] != l.IPv6 {
		t.Errorf("names: %v", got)
	}
	if name, ok := dir.NameOf(l.IPv6); !ok || !strings.HasSuffix(name, ".dual") {
		t.Errorf("NameOf IPv6: %q %v", name, ok)
	}
	dir.Close()
	for _, x := range append(l2, l, lo) {
		x.Release()
	}

	// The store's /48 stays: a network made again gets the same /64.
	if _, err := s.Remove("dual"); err != nil {
		t.Fatal(err)
	}
	if d2, err := s.CreateWith("dual", CreateOptions{IPv6: true}); err != nil || d2.Subnet6 != d.Subnet6 {
		t.Errorf("made again: %+v %v", d2, err)
	}
}
