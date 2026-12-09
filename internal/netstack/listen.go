package netstack

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"
)

// pairTries is how many host ports listenPublished tries for random ports
// that share one, before it gives up.
const pairTries = 8

// listenFuncs open a published port's host socket; tests replace them.
var (
	listenTCP = func(a netip.AddrPort) (net.Listener, error) { return net.Listen("tcp", a.String()) }
	listenUDP = func(a netip.AddrPort) (*net.UDPConn, error) {
		return net.ListenUDP("udp", net.UDPAddrFromAddrPort(a))
	}
)

// listenPublished opens a host socket for each of ps, in its order. Random
// ports with the same guest port and protocol on different addresses, as
// one -p without an address gives on 127.0.0.1 and ::1, share a host port,
// as Docker gives a port's IPv4 and IPv6 bindings one: the first takes
// whatever the system gives it, and the others that port, the group trying
// again with another if one of them finds it taken.
func listenPublished(ps []Port) ([]publishedSocket, error) {
	socks := make([]publishedSocket, len(ps))
	fail := func(err error) ([]publishedSocket, error) {
		for _, s := range socks {
			s.close()
		}
		return nil, err
	}
	for i, p := range ps {
		if p.Random() {
			continue
		}
		s, err := listenOne(p, p.Host)
		if err != nil {
			return fail(fmt.Errorf("publishing port %s: %w", p, err))
		}
		socks[i] = s
	}
	for _, g := range pairGroups(ps) {
		if err := listenGroup(ps, g, socks); err != nil {
			return fail(err)
		}
	}
	return socks, nil
}

// pairGroups are the indexes of ps's random ports, grouped as they share a
// host port: by guest port and protocol, no address twice in a group.
func pairGroups(ps []Port) [][]int {
	type key struct {
		guest uint16
		proto string
	}
	var groups [][]int
	open := map[key][]int{} // indexes into groups
next:
	for i, p := range ps {
		if !p.Random() {
			continue
		}
		k := key{p.Guest, p.Protocol()}
		for _, gi := range open[k] {
			taken := false
			for _, j := range groups[gi] {
				taken = taken || ps[j].Host.Addr() == p.Host.Addr()
			}
			if !taken {
				groups[gi] = append(groups[gi], i)
				continue next
			}
		}
		open[k] = append(open[k], len(groups))
		groups = append(groups, []int{i})
	}
	return groups
}

// listenGroup opens the sockets of a group of random ports on one host
// port, into socks.
func listenGroup(ps []Port, g []int, socks []publishedSocket) error {
	var err error
	for try := 0; try < pairTries; try++ {
		var port uint16
		for n, i := range g {
			p := ps[i]
			var s publishedSocket
			if s, err = listenOne(p, netip.AddrPortFrom(p.Host.Addr(), port)); err != nil {
				break
			}
			socks[i] = s
			if n == 0 {
				port = s.port()
			}
		}
		if err == nil {
			return nil
		}
		for _, i := range g {
			socks[i].close()
			socks[i] = publishedSocket{}
		}
		if port == 0 || !addrInUse(err) {
			break // the first failed, with port 0: no other port will do
		}
	}
	return fmt.Errorf("publishing port %s: %w", ps[g[0]], err)
}

func listenOne(p Port, a netip.AddrPort) (publishedSocket, error) {
	var s publishedSocket
	var err error
	if p.Protocol() == "udp" {
		s.pc, err = listenUDP(a)
	} else {
		s.ln, err = listenTCP(a)
	}
	return s, err
}

// port is the host port the socket is bound to.
func (p publishedSocket) port() uint16 {
	switch {
	case p.pc != nil:
		return uint16(p.pc.LocalAddr().(*net.UDPAddr).Port)
	case p.ln != nil:
		if a, ok := p.ln.Addr().(*net.TCPAddr); ok {
			return uint16(a.Port)
		}
	}
	return 0
}

// WSAEADDRINUSE, as Windows says a port is taken.
const wsaeAddrInUse = syscall.Errno(10048)

func addrInUse(err error) bool {
	return errors.Is(err, wsaeAddrInUse) || errors.Is(err, syscall.EADDRINUSE)
}

// HasIPv6Loopback reports whether the host can listen on ::1: Windows can
// have IPv6 turned off, and then ports published without an address listen
// on 127.0.0.1 alone, as Docker publishes none on IPv6 where the host has
// none.
func HasIPv6Loopback() bool {
	ipv6Once.Do(func() {
		ln, err := net.Listen("tcp", "[::1]:0")
		if err == nil {
			ln.Close()
			ipv6OK = true
		}
	})
	return ipv6OK
}

var (
	ipv6Once sync.Once
	ipv6OK   bool
)
