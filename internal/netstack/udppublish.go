package netstack

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
)

// udpFlowsPerPort bounds the clients a published UDP port serves at once;
// datagrams from more are dropped until a flow ends.
const udpFlowsPerPort = 1024

// udpFlowIn is a client's flow to a published UDP port: a socket in the
// stack, from the gateway as a published TCP port's connections are, to
// the guest's port, whose replies go back to the client.
type udpFlowIn struct {
	guest  *gonet.UDPConn
	last   atomic.Int64 // when anything last went either way, in UnixNano
	closed atomic.Bool
}

func (f *udpFlowIn) Close() error {
	f.closed.Store(true)
	return f.guest.Close()
}

// udpFlowKey names a client's flow to a published UDP port.
type udpFlowKey struct {
	port   uint16
	client netip.AddrPort
}

// udpFlows are a stack's flows from clients of published UDP ports.
type udpFlows struct {
	mu    sync.Mutex
	flows map[udpFlowKey]*udpFlowIn
	count map[uint16]int // flows to each guest port
}

// datagramIn carries a datagram a client sent published UDP port pc to the
// guest's port, in the client's flow, which ends when neither side has
// sent anything for udpIdle, as Docker's proxy keeps them.
//
// The flow reaches the guest's IPv6 address for a client that came over
// IPv6, if it has one, as publish does, but with nothing to fall back on:
// UDP has no refusal to tell.
func (s *Stack) datagramIn(pc *net.UDPConn, port uint16, client netip.AddrPort, data []byte) {
	u := &s.udpIn
	k := udpFlowKey{port, client}
	u.mu.Lock()
	f := u.flows[k]
	if f == nil {
		if u.count[port] >= udpFlowsPerPort {
			u.mu.Unlock()
			s.udpInDropped.Add(1)
			return
		}
		a := s.cfg.Addresses.guests(!client.Addr().Unmap().Is4())[0]
		guest := tcpip.FullAddress{NIC: nicID, Addr: addr(a), Port: port}
		c, err := gonet.DialUDP(s.stack, nil, &guest, protocol(a))
		if err != nil {
			u.mu.Unlock()
			s.cfg.Logf("published port %d/udp: %v", port, err)
			return
		}
		f = &udpFlowIn{guest: c}
		if !s.track(f) {
			u.mu.Unlock()
			c.Close()
			return
		}
		f.last.Store(time.Now().UnixNano())
		if u.flows == nil {
			u.flows, u.count = map[udpFlowKey]*udpFlowIn{}, map[uint16]int{}
		}
		u.flows[k] = f
		u.count[port]++
		s.udpFlowsIn.Add(1)
		go func() {
			s.replyUDP(pc, f, client)
			u.mu.Lock()
			delete(u.flows, k)
			u.count[port]--
			u.mu.Unlock()
			s.untrack(f)
			f.Close()
		}()
	}
	u.mu.Unlock()
	f.last.Store(time.Now().UnixNano())
	// A guest that is not listening yet answers port unreachable, which
	// the flow's next read reports; it does not end the flow.
	f.guest.Write(data)
}

// replyUDP sends the guest's replies on a flow back to its client, until
// the flow has been idle for udpIdle or is closed.
func (s *Stack) replyUDP(pc *net.UDPConn, f *udpFlowIn, client netip.AddrPort) {
	buf := make([]byte, 64<<10)
	for {
		f.guest.SetReadDeadline(time.Now().Add(udpIdle))
		n, err := f.guest.Read(buf)
		if f.closed.Load() || s.ctx.Err() != nil || errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if time.Since(time.Unix(0, f.last.Load())) >= udpIdle {
					return
				}
				continue
			}
			// Port unreachable, from a guest not listening yet: the next
			// datagram may find it listening.
			time.Sleep(time.Millisecond)
			continue
		}
		f.last.Store(time.Now().UnixNano())
		pc.WriteToUDPAddrPort(buf[:n], client)
	}
}
