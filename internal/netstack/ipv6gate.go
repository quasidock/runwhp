package netstack

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// IPv6Gate is r, but for IPv6 addresses, which it gives only while have
// says the host reaches them. Without a route to IPv6 beyond it, an AAAA
// answer would send clients to addresses they cannot reach, and those
// that try IPv6 first would wait out each attempt; with none, they go
// straight to IPv4, as runwhp's guests did before they had IPv6.
func IPv6Gate(r Resolver, have func() bool) Resolver { return ipv6Gate{r, have} }

type ipv6Gate struct {
	Resolver
	have func() bool
}

func (g ipv6Gate) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if network == "ip6" && !g.have() {
		return nil, nil
	}
	ips, err := g.Resolver.LookupNetIP(ctx, network, host)
	if network == "ip" && err == nil && !g.have() {
		ips = slices.DeleteFunc(ips, func(a netip.Addr) bool { return a.Is6() && !a.Is4In6() })
	}
	return ips, err
}

// hostIPv6For is how long HostHasIPv6 trusts what it found.
const hostIPv6For = 10 * time.Second

var hostIPv6 struct {
	mu sync.Mutex
	at time.Time
	ok bool
}

// HostHasIPv6 says whether the host has a route to IPv6 addresses beyond
// it: whether a UDP socket connects to one, which sends nothing, from a
// global address. It looks again once what it found is 10 s old.
func HostHasIPv6() bool {
	hostIPv6.mu.Lock()
	defer hostIPv6.mu.Unlock()
	if !hostIPv6.at.IsZero() && time.Since(hostIPv6.at) < hostIPv6For {
		return hostIPv6.ok
	}
	hostIPv6.at, hostIPv6.ok = time.Now(), routesIPv6()
	return hostIPv6.ok
}

// routesIPv6 is HostHasIPv6's check, unremembered.
func routesIPv6() bool {
	c, err := net.DialUDP("udp6", nil, &net.UDPAddr{IP: net.ParseIP("2001:4860:4860::8888"), Port: 53})
	if err != nil {
		return false
	}
	defer c.Close()
	local, ok := netip.AddrFromSlice(c.LocalAddr().(*net.UDPAddr).IP)
	return ok && local.IsGlobalUnicast() && !local.IsPrivate()
}
