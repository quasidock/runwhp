//go:build windows

package vmm

import (
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/network"
)

// A container on an IPv4-only, a dual-stack and an IPv6-only network: each
// device has the addresses of its network; IPv4's default route goes
// through the first network with IPv4, IPv6's through the first with IPv6;
// the hostname is at every address, IPv4's then IPv6's.
func TestOpenIPv6Networks(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	sub6 := func(s string) netip.Prefix { return netip.MustParsePrefix(s) }
	a, err := st.Create("a4")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateWith("b46", network.CreateOptions{IPv6: true, Subnet6: sub6("fd00:b::/64")})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.CreateWith("c6", network.CreateOptions{IPv6: true, NoIPv4: true, Subnet6: sub6("fd00:c::/64")})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &container.Config{ID: container.NewID(), Hostname: "h", Network: true, NetworkMode: "a4",
		Networks: []container.Attachment{
			{Network: a.ID, Name: "a4"},
			{Network: b.ID, Name: "b46", IPv6: "fd00:b::99"},
			{Network: c.ID, Name: "c6"},
		}}
	n, err := openNetwork(root, cfg, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer n.close(t.Logf)
	want := []guestspec.Network{
		{MAC: "02:42:ac:12:00:02", Address: "172.18.0.2/16", Gateway: "172.18.0.1", MTU: 65520},
		{MAC: "02:42:ac:13:00:02", Address: "172.19.0.2/16", Address6: "fd00:b::99/64", Gateway6: "fd00:b::1", MTU: 65520},
		{MAC: "02:42:00:00:00:02", Address6: "fd00:c::2/64", MTU: 65520},
	}
	if !reflect.DeepEqual(n.specs, want) {
		t.Errorf("specs\n%+v\nwant\n%+v", n.specs, want)
	}
	if want := []string{"172.18.0.2", "172.19.0.2", "fd00:b::99", "fd00:c::2"}; !reflect.DeepEqual(n.hostnameAddrs, want) {
		t.Errorf("hostname addresses %q", n.hostnameAddrs)
	}
	if r := routes(n.leases); r != (guestspec.Route{MAC: "02:42:ac:12:00:02", Gateway: "172.18.0.1", MAC6: "02:42:ac:13:00:02", Gateway6: "fd00:b::1"}) {
		t.Errorf("routes %+v", r)
	}

	// Leaving the dual-stack network moves IPv6's default route alone.
	ch := n.change([]*network.Lease{n.leases[0], n.leases[2]})
	if ch.Route == nil || *ch.Route != (guestspec.Route{MAC: "02:42:ac:12:00:02", Gateway: "172.18.0.1", MAC6: "02:42:00:00:00:02", Gateway6: "fd00:c::1"}) || ch.Embedded != "" {
		t.Errorf("change %+v %+v", ch, ch.Route)
	}
	// Leaving the IPv6-only one moves nothing.
	if ch := n.change(n.leases[:2]); ch.Route != nil {
		t.Errorf("change %+v", ch.Route)
	}

	// On the IPv6-only network alone, DNS is at its IPv6 gateway.
	only := &container.Config{ID: container.NewID(), Hostname: "o", Network: true, NetworkMode: "c6",
		Networks: []container.Attachment{{Network: c.ID, Name: "c6"}}}
	o, err := openNetwork(root, only, true, false, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer o.close(t.Logf)
	if o.resolv.Embedded != "fd00:c::1" || o.specs[0].Gateway6 != "fd00:c::1" || o.specs[0].Gateway != "" || o.specs[0].Address != "" {
		t.Errorf("IPv6 only: resolv %+v, specs %+v", o.resolv, o.specs)
	}
	if files, err := openNetwork(root, only, false, false, t.Logf); err != nil || files.resolv.Embedded != "fd00:c::1" {
		t.Errorf("IPv6 only, without devices: %+v %v", files, err)
	}

	// --ip6 on a network without IPv6, or not IPv6 at all.
	bad := &container.Config{ID: container.NewID(), Network: true, Networks: []container.Attachment{{Network: a.ID, Name: "a4", IPv6: "fd00:a::5"}}}
	if _, err := openNetwork(root, bad, true, false, t.Logf); err == nil || !strings.Contains(err.Error(), "no configured subnet contains IP address fd00:a::5") {
		t.Errorf("--ip6 on an IPv4-only network: %v", err)
	}
	if _, err := request(container.Attachment{Name: "x", IPv6: "172.18.0.5"}); err == nil {
		t.Error("an IPv4 address taken for --ip6")
	}
	if _, err := request(container.Attachment{Name: "x", IPv4: "fd00::5"}); err == nil {
		t.Error("an IPv6 address taken for --ip")
	}
}

func TestDNSUpstreamIPv6(t *testing.T) {
	subnets := []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("fd00:b::/64")}
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	cfg := &container.Config{DNS: []string{"2001:4860:4860::8888", "::1", "fd00:b::1", "fd00:b::9"}, HostGateway: true}
	got := dnsUpstream(cfg, subnets, logf)
	want := []netip.AddrPort{netip.MustParseAddrPort("[2001:4860:4860::8888]:53"), netip.MustParseAddrPort("[::1]:53"), netip.MustParseAddrPort("[::1]:53")}
	if !reflect.DeepEqual(got, want) || len(logged) != 1 || !strings.Contains(logged[0], "fd00:b::9") {
		t.Errorf("got %v, logged %q", got, logged)
	}
}
