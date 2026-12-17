package netstack

import (
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// Publisher serves a container's published ports on the host: it holds
// their host sockets, and carries each connection, and each client's
// datagrams, to its target, the stack of the network the container is
// reached through, which may change while the container runs, as its
// networks do. With no target, connections are closed and datagrams
// dropped. Ports can be added and removed as it serves, as a container
// on the host's network listens and stops.
type Publisher struct {
	mu     sync.Mutex // guards ports and socks, and closed's change
	ports  []Port
	socks  []publishedSocket
	target atomic.Pointer[Stack]
	logf   func(string, ...any)
	wg     sync.WaitGroup
	once   sync.Once
	closed atomic.Bool
}

// Publish opens a host socket for each of ports, as Config.Publish's are
// opened, and serves them, with no target yet. A port that cannot be
// published fails it.
func Publish(ports []Port, logf func(string, ...any)) (*Publisher, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	socks, err := listenPublished(ports)
	if err != nil {
		return nil, err
	}
	p := &Publisher{logf: logf}
	p.serve(ports, socks)
	return p, nil
}

// serve keeps ports, bound to socks, and serves them; it runs with p.mu
// held, or before p is shared.
func (p *Publisher) serve(ports []Port, socks []publishedSocket) {
	p.ports = append(p.ports, ports...)
	p.socks = append(p.socks, socks...)
	p.wg.Add(len(socks))
	for i, s := range socks {
		if s.pc != nil {
			go p.serveUDP(s.pc, ports[i].Guest)
		} else {
			go p.serveTCP(s.ln, ports[i].Guest)
		}
	}
}

// Add opens a host socket for each of ports, as Publish opens its own, and
// serves them through the target: all of them, or, if one cannot be
// published, none, the error saying which and why. It gives the ports as
// bound, as Ports does.
func (p *Publisher) Add(ports []Port) ([]Port, error) {
	socks, err := listenPublished(ports)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed.Load() {
		for _, s := range socks {
			s.close()
		}
		return nil, net.ErrClosed
	}
	p.serve(ports, socks)
	return bound(ports, socks), nil
}

// Remove closes the host sockets of the ports published for the guest's
// port guest over proto, "tcp" or "udp", and gives them, as bound.
// Connections and flows they carried go on until they end.
func (p *Publisher) Remove(guest uint16, proto string) []Port {
	p.mu.Lock()
	defer p.mu.Unlock()
	var gone []Port
	ports, socks := p.ports[:0], p.socks[:0]
	for i, port := range p.ports {
		if port.Guest != guest || port.Protocol() != proto {
			ports, socks = append(ports, port), append(socks, p.socks[i])
			continue
		}
		gone = append(gone, bound([]Port{port}, p.socks[i:i+1])...)
		p.socks[i].close()
	}
	clear(p.ports[len(ports):])
	clear(p.socks[len(socks):])
	p.ports, p.socks = ports, socks
	return gone
}

// SetTarget has the ports reach the guest through s from now on, or
// nowhere if s is nil. Connections and flows already carried through
// another stack go on until they end, or it closes.
func (p *Publisher) SetTarget(s *Stack) { p.target.Store(s) }

// Target is the stack the ports reach the guest through, or nil.
func (p *Publisher) Target() *Stack { return p.target.Load() }

// Ports are the published ports, as bound: a random port has the host port
// the system gave it.
func (p *Publisher) Ports() []Port {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return bound(p.ports, p.socks)
}

// bound is ports as socks are bound: a random port has the host port the
// system gave it.
func bound(ports []Port, socks []publishedSocket) []Port {
	ps := make([]Port, 0, len(socks))
	for i, sock := range socks {
		port := ports[i]
		if n := sock.port(); n != 0 {
			port.Host = netip.AddrPortFrom(port.Host.Addr(), n)
		}
		ps = append(ps, port)
	}
	return ps
}

// Close closes the host sockets, and waits for the goroutines serving them.
func (p *Publisher) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.mu.Lock()
		p.closed.Store(true)
		for _, s := range p.socks {
			s.close()
		}
		p.mu.Unlock()
		p.wg.Wait()
	})
}

// serveTCP accepts host connections on a published port and carries each to
// the guest through the target.
func (p *Publisher) serveTCP(ln net.Listener, port uint16) {
	defer p.wg.Done()
	for {
		c, err := ln.Accept()
		if err != nil {
			if p.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			p.logf("accepting on %s: %v", ln.Addr(), err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		s := p.target.Load()
		if s == nil {
			c.Close()
			continue
		}
		go s.publish(c, port)
	}
}

// serveUDP reads the datagrams clients send a published UDP port, and has
// the target carry each to the guest.
func (p *Publisher) serveUDP(pc *net.UDPConn, port uint16) {
	defer p.wg.Done()
	buf := make([]byte, 64<<10)
	for {
		n, client, err := pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			if p.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			p.logf("reading on %s: %v", pc.LocalAddr(), err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if s := p.target.Load(); s != nil {
			s.datagramIn(pc, port, client, buf[:n])
		}
	}
}
