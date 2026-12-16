package netstack

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

// Echo is an ICMP echo request the guest sent beyond the stack, to be sent
// again from the host.
type Echo struct {
	Dst     netip.Addr
	TTL     uint8
	DF      bool // don't fragment
	Data    []byte
	Timeout time.Duration
}

// EchoReply is what came back for an Echo: an echo reply from Dst, or, with
// TTLExpired, word from the router at From that the request's TTL ran out.
type EchoReply struct {
	From       netip.Addr
	TTL        uint8
	TTLExpired bool
}

// ErrNoReply is a Pinger's error for a request nothing answered in time.
var ErrNoReply = errors.New("no reply")

// ErrUnreachable is a Pinger's error for a destination the host has no
// route to.
var ErrUnreachable = errors.New("no route to the destination")

// Pinger sends an echo request from the host and waits for what answers it.
type Pinger func(ctx context.Context, e Echo) (EchoReply, error)

const (
	pingsInFlight = 64
	pingTimeout   = 4 * time.Second
	maxPingData   = 65500
)

// forwardICMP takes the guest's ICMP packets that the stack itself would not
// answer: echo requests for addresses beyond the link. Each is sent again
// from the host, and its reply, or the time-exceeded a router sends, is
// written to the guest from where it came. It runs on the stack's inbound
// path, so the ping waits on a goroutine of its own. Returning false leaves
// the packet to the stack, which answers echoes to its own addresses, the
// gateway's and DNS's; returning true for one of those would silence them.
func (s *Stack) forwardICMP(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	h := header.ICMPv4(pkt.TransportHeader().Slice())
	if len(h) < header.ICMPv4MinimumSize || h.Type() != header.ICMPv4Echo {
		return false
	}
	if s.ownAddress(id.LocalAddress) {
		return false
	}
	dst, ok := s.targetAddr(id.LocalAddress)
	if !ok {
		s.refused.Add(1)
		return true
	}
	ping := s.cfg.Ping
	if ping == nil {
		return true
	}
	select {
	case s.pings <- struct{}{}:
	default:
		s.pingsDropped.Add(1)
		return true
	}

	// The packet is the stack's again once this returns: copy what the
	// reply needs.
	ip := header.IPv4(pkt.NetworkHeader().Slice())
	msg := stack.PayloadSince(pkt.TransportHeader())
	req := append([]byte(nil), msg.AsSlice()...)
	msg.Release()
	if len(req)-header.ICMPv4MinimumSize > maxPingData {
		<-s.pings
		return true
	}
	// A time-exceeded message quotes the datagram's header and its first 8
	// bytes.
	quoted := append(append([]byte(nil), ip[:ip.HeaderLength()]...), req[:header.ICMPv4MinimumSize]...)
	ttl, df := ip.TTL(), ip.Flags()&header.IPv4FlagDontFragment != 0
	guest, asked := id.RemoteAddress, id.LocalAddress
	guestMAC := header.Ethernet(pkt.LinkHeader().Slice()).SourceAddress()
	s.pingsSent.Add(1)

	go func() {
		defer func() { <-s.pings }()
		// The stack is the guest's first hop: a TTL that would not survive
		// it ends here, as at a router.
		if ttl <= 1 {
			s.writeICMP(guestMAC, addr(s.cfg.Addresses.Gateway), guest, 64, timeExceeded(quoted))
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, pingTimeout)
		defer cancel()
		r, err := ping(ctx, Echo{Dst: dst, TTL: ttl - 1, DF: df, Data: req[header.ICMPv4MinimumSize:], Timeout: pingTimeout})
		if err != nil {
			if !errors.Is(err, ErrNoReply) && s.ctx.Err() == nil {
				s.cfg.Logf("ping %s: %v", dst, err)
			}
			return
		}
		if r.TTLExpired {
			s.writeICMP(guestMAC, addr(r.From), guest, hopTTL(r.TTL), timeExceeded(quoted))
			return
		}
		reply := req
		header.ICMPv4(reply).SetType(header.ICMPv4EchoReply)
		header.ICMPv4(reply).SetCode(0)
		// The reply comes from the address the guest asked, which is not
		// dst when host-gateway mapped the gateway to the host's loopback.
		s.writeICMP(guestMAC, asked, guest, hopTTL(r.TTL), reply)
	}()
	return true
}

// forwardICMP6 is forwardICMP for ICMPv6: echo requests beyond the link
// are sent again from the host. The rest, and echoes to the gateway, are
// the stack's.
func (s *Stack) forwardICMP6(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	h := header.ICMPv6(pkt.TransportHeader().Slice())
	if len(h) < header.ICMPv6EchoMinimumSize || h.Type() != header.ICMPv6EchoRequest {
		return false
	}
	if s.ownAddress(id.LocalAddress) {
		return false
	}
	dst, ok := s.targetAddr(id.LocalAddress)
	if !ok {
		s.refused.Add(1)
		return true
	}
	ping := s.cfg.Ping
	if ping == nil {
		return true
	}
	select {
	case s.pings <- struct{}{}:
	default:
		s.pingsDropped.Add(1)
		return true
	}

	ip := header.IPv6(pkt.NetworkHeader().Slice())
	msg := stack.PayloadSince(pkt.TransportHeader())
	req := append([]byte(nil), msg.AsSlice()...)
	msg.Release()
	if len(req)-header.ICMPv6EchoMinimumSize > maxPingData {
		<-s.pings
		return true
	}
	// A time-exceeded message quotes as much of the packet as fits in
	// IPv6's least MTU.
	quoted := append(append([]byte(nil), ip[:header.IPv6MinimumSize]...), req...)
	quoted = quoted[:min(len(quoted), header.IPv6MinimumMTU-header.IPv6MinimumSize-header.ICMPv6MinimumSize)]
	hops := ip.HopLimit()
	guest, asked := id.RemoteAddress, id.LocalAddress
	guestMAC := header.Ethernet(pkt.LinkHeader().Slice()).SourceAddress()
	s.pingsSent.Add(1)

	go func() {
		defer func() { <-s.pings }()
		if hops <= 1 {
			s.writeICMP6(guestMAC, addr(s.cfg.Addresses.Gateway6), guest, 64, timeExceeded6(quoted))
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, pingTimeout)
		defer cancel()
		r, err := ping(ctx, Echo{Dst: dst, TTL: hops - 1, Data: req[header.ICMPv6EchoMinimumSize:], Timeout: pingTimeout})
		if errors.Is(err, ErrUnreachable) {
			// As a router without a route says, so the guest learns at
			// once: hosts without IPv6 beyond them are common.
			s.writeICMP6(guestMAC, addr(s.cfg.Addresses.Gateway6), guest, 64, unreachable6(quoted))
			return
		}
		if err != nil {
			if !errors.Is(err, ErrNoReply) && s.ctx.Err() == nil {
				s.cfg.Logf("ping %s: %v", dst, err)
			}
			return
		}
		if r.TTLExpired {
			s.writeICMP6(guestMAC, addr(r.From), guest, hopTTL(r.TTL), timeExceeded6(quoted))
			return
		}
		reply := req
		header.ICMPv6(reply).SetType(header.ICMPv6EchoReply)
		header.ICMPv6(reply).SetCode(0)
		s.writeICMP6(guestMAC, asked, guest, hopTTL(r.TTL), reply)
	}()
	return true
}

// unreachable6 is an ICMPv6 destination-unreachable message, no route to
// the destination, quoting the packet that had none.
func unreachable6(quoted []byte) []byte {
	m := timeExceeded6(quoted)
	header.ICMPv6(m).SetType(header.ICMPv6DstUnreachable)
	header.ICMPv6(m).SetCode(header.ICMPv6NetworkUnreachable)
	return m
}

// timeExceeded6 is an ICMPv6 time-exceeded message, hop limit exceeded in
// transit, quoting the packet whose hop limit ran out.
func timeExceeded6(quoted []byte) []byte {
	m := make([]byte, header.ICMPv6MinimumSize+len(quoted))
	header.ICMPv6(m).SetType(header.ICMPv6TimeExceeded)
	header.ICMPv6(m).SetCode(header.ICMPv6HopLimitExceeded)
	copy(m[header.ICMPv6MinimumSize:], quoted)
	return m
}

// writeICMP6 is writeICMP for ICMPv6.
func (s *Stack) writeICMP6(guestMAC tcpip.LinkAddress, src, dst tcpip.Address, hops uint8, msg []byte) {
	h := header.ICMPv6(msg)
	h.SetChecksum(0)
	h.SetChecksum(header.ICMPv6Checksum(header.ICMPv6ChecksumParams{Header: h, Src: src, Dst: dst}))
	pkt := make([]byte, header.IPv6MinimumSize+len(msg))
	header.IPv6(pkt).Encode(&header.IPv6Fields{
		PayloadLength:     uint16(len(msg)),
		TransportProtocol: header.ICMPv6ProtocolNumber,
		HopLimit:          hops,
		SrcAddr:           src,
		DstAddr:           dst,
	})
	copy(pkt[header.IPv6MinimumSize:], msg)
	s.writeToGuest(guestMAC, ipv6.ProtocolNumber, pkt)
}

// timeExceeded is an ICMP time-exceeded message, TTL exceeded in transit,
// quoting the datagram whose TTL ran out.
func timeExceeded(quoted []byte) []byte {
	m := make([]byte, header.ICMPv4MinimumSize+len(quoted))
	header.ICMPv4(m).SetType(header.ICMPv4TimeExceeded)
	header.ICMPv4(m).SetCode(header.ICMPv4TTLExceeded)
	copy(m[header.ICMPv4MinimumSize:], quoted)
	return m
}

// writeICMP writes an ICMP message to the guest from src, which need not be
// one of the stack's own addresses.
func (s *Stack) writeICMP(guestMAC tcpip.LinkAddress, src, dst tcpip.Address, ttl uint8, msg []byte) {
	h := header.ICMPv4(msg)
	h.SetChecksum(0)
	h.SetChecksum(header.ICMPv4Checksum(h, 0))
	pkt := make([]byte, header.IPv4MinimumSize+len(msg))
	ip := header.IPv4(pkt)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(pkt)),
		TTL:         ttl,
		Protocol:    uint8(header.ICMPv4ProtocolNumber),
		SrcAddr:     src,
		DstAddr:     dst,
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	copy(pkt[header.IPv4MinimumSize:], msg)
	s.writeToGuest(guestMAC, ipv4.ProtocolNumber, pkt)
}

// writeToGuest writes IP packet pkt to the guest.
func (s *Stack) writeToGuest(guestMAC tcpip.LinkAddress, proto tcpip.NetworkProtocolNumber, pkt []byte) {
	// Close takes the lock before it closes the stack, so no write lands
	// on a stack that is closing.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if err := s.stack.WritePacketToRemote(nicID, guestMAC, proto, buffer.MakeWithData(pkt)); err != nil {
		s.cfg.Logf("icmp to the guest: %s", err)
	}
}

// ownAddress reports whether a is one of the stack's own addresses on the
// link, which the stack answers itself.
func (s *Stack) ownAddress(a tcpip.Address) bool {
	as := s.cfg.Addresses
	for _, own := range []netip.Addr{as.Gateway, as.DNS, as.Gateway6} {
		if own.IsValid() && a == addr(own) {
			return true
		}
	}
	return false
}

// hopTTL is the TTL a reply that reached the host with ttl has once the
// stack, a hop on its way to the guest, has passed it on.
func hopTTL(ttl uint8) uint8 {
	if ttl <= 1 {
		return 64 // the pinger did not say
	}
	return ttl - 1
}
