// Package netswitch joins guests on a user-defined network without a switch
// of their own: each guest's VMM routes its guest's Ethernet frames for the
// others straight to their VMMs, and answers its guest's ARP requests for
// them. Frames for anything else, the gateway, its DNS server and the
// outside, go to the guest's own user-mode stack, as on runwhp's default
// network.
//
// A Router sits on one guest's link to one network. FromGuest takes the
// guest's frames on the vCPU thread, so it never blocks, never touches the
// disk, and never hands a frame back to the guest itself: it only looks
// peers up in a Directory and hands frames to Links, which carry them on
// goroutines of their own. Each frame for a peer is classified by its
// Ethernet header:
//
//   - ARP for the gateway, and frames for the gateway's MAC, go to the local
//     stack; ARP requests for a live peer are answered from a goroutine, with
//     the peer's MAC, which is derived from its address; one for a peer the
//     directory does not know yet is answered once a fresh reading of the
//     network finds it; other ARP is dropped.
//   - On a network with IPv6, neighbour solicitations are ARP's: one for
//     the gateway goes to the local stack, and one for a live peer, at its
//     address or at the link-local address its MAC makes, is answered from
//     a goroutine, or once a fresh reading finds the peer. Duplicate
//     address detection, router and multicast listener messages, and
//     unsolicited advertisements, which have no one to reach here, are
//     dropped. A network without IPv6 hands IPv6 to the local stack, which
//     drops it.
//   - Broadcast, and IPv4 and IPv6 multicast frames go to every live peer,
//     as a bridge floods them, and not to the local stack, which takes
//     none.
//   - Frames for a peer's MAC go to that peer, if it is live, and only if
//     the guest sent them from its own MAC. One for a MAC the directory
//     does not know yet goes once a fresh reading finds a peer with it:
//     the MAC follows from the address, so a guest that knew it sends to a
//     peer that reuses the address without asking first.
//   - Anything else is dropped.
//
// Frames from peers reach the guest only from the peer's own MAC, and only
// for the guest's MAC, broadcast or multicast; a partial checksum a peer
// left goes on to the guest as it is, or is finished for one that cannot
// take it, by the device.
package netswitch

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quasidock/runwhp/internal/virtio"
)

// Peer is a guest on a network: its container, addresses and MAC. IP is
// its IPv4 address, on a network with IPv4, and IPv6 its IPv6 one, on a
// network with IPv6.
type Peer struct {
	Container string
	IP        netip.Addr
	IPv6      netip.Addr
	MAC       [6]byte
}

// MAC is the MAC address of a guest at ip on a user-defined network:
// 02:42 and the address, as Docker's were, or for an IPv6 address, as on
// a network without IPv4, its last 32 bits. Every address has one; on a
// network with IPv4 the router reads a frame's destination address back
// from it.
func MAC(ip netip.Addr) [6]byte {
	if ip.Is6() && !ip.Is4In6() {
		a := ip.As16()
		return [6]byte{0x02, 0x42, a[12], a[13], a[14], a[15]}
	}
	a := ip.Unmap().As4()
	return [6]byte{0x02, 0x42, a[0], a[1], a[2], a[3]}
}

// Addr is the address the peer's MAC follows from: its IPv4 address, or on
// a network without IPv4 its IPv6 one.
func (p Peer) Addr() netip.Addr {
	if p.IP.IsValid() {
		return p.IP
	}
	return p.IPv6
}

// MACString formats a MAC address as Docker does.
func MACString(m [6]byte) string {
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", m[0], m[1], m[2], m[3], m[4], m[5])
}

// ours says whether MAC could have made m.
func ours(m [6]byte) bool { return m[0] == 0x02 && m[1] == 0x42 }

// linkLocal is the link-local address Linux gives an interface with MAC m,
// by EUI-64.
func linkLocal(m [6]byte) netip.Addr {
	return netip.AddrFrom16([16]byte{0: 0xfe, 1: 0x80, 8: m[0] ^ 2, 9: m[1], 10: m[2], 11: 0xff, 12: 0xfe, 13: m[3], 14: m[4], 15: m[5]})
}

// macOfLinkLocal is the MAC an EUI-64 link-local address was made from.
func macOfLinkLocal(ip netip.Addr) ([6]byte, bool) {
	a := ip.As16()
	if !ip.Is6() || [8]byte(a[0:8]) != [8]byte{0xfe, 0x80} || a[11] != 0xff || a[12] != 0xfe {
		return [6]byte{}, false
	}
	return [6]byte{a[8] ^ 2, a[9], a[10], a[13], a[14], a[15]}, true
}

// Directory knows the live guests on a network.
type Directory interface {
	// Lookup finds the live guest at ip other than this one. It must not
	// block: when it does not know ip, it may look for it in the
	// background, and say no meanwhile.
	Lookup(ip netip.Addr) (Peer, bool)
	// Await is Lookup in a reading of the network made after it was
	// called, so it finds a guest that joined since the last. It may
	// block, and is called off the vCPU thread.
	Await(ip netip.Addr) (Peer, bool)
	// LookupMAC and AwaitMAC are Lookup and Await by the guest's MAC.
	LookupMAC(mac [6]byte) (Peer, bool)
	AwaitMAC(mac [6]byte) (Peer, bool)
	// ForeignMACs reports whether a guest on the network has a MAC that
	// MAC did not make, one it asked for; it must not block.
	ForeignMACs() bool
	// Peers are every live guest other than this one; it must not block.
	Peers() []Peer
}

// Links carry frames to peers.
type Links interface {
	// Send queues frame for p, taking ownership of it: it gives the frame
	// to virtio.PutFrame once written or dropped, so no other send may
	// share it. It must not block: a frame that cannot be queued is
	// dropped, as a switch drops one.
	Send(p Peer, frame []byte, off virtio.Offload)
}

// Router routes one guest's frames on one network. Set its fields, then
// Start it; Close stops it.
type Router struct {
	// Self is this guest.
	Self Peer
	// Gateway and Gateway6 are the network's gateways, IPv4 and IPv6,
	// which the local stack answers at, with GatewayMAC. A network without
	// IPv4 has no Gateway; one without IPv6 has no Gateway6, and the
	// router carries no IPv6.
	Gateway    netip.Addr
	Gateway6   netip.Addr
	GatewayMAC [6]byte
	// Local hands a frame to the local stack; it must not block.
	Local func(frame []byte)
	// LocalParts, if set, is Local for FromGuestParts: it gets the frame's
	// parts, to copy from before it returns.
	LocalParts func(parts [][]byte)
	// Deliver hands a frame to the guest; it must not block.
	Deliver func(frame []byte, off virtio.Offload)
	Dir     Directory
	Links   Links
	// Isolated routers carry no IP between the guest and its peers, as
	// Docker's enable_icc=false drops it; ARP and neighbour solicitations
	// are still answered.
	Isolated bool

	answers   chan answer
	pending   chan pendingFrame
	absent    map[absentKey]time.Time // the slow goroutine's: see await
	done      chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once

	// Counters, for Stats.
	toLocal, toPeers, flooded, fromPeers, answered, dropped, refused atomic.Uint64
}

// answer is an ARP request or neighbour solicitation of the guest's for a
// peer, to answer as the peer would.
type answer struct {
	peer  Peer
	await absentKey // when valid, the peer is not known yet: look for it
	// ARP: the guest's address.
	spa [4]byte
	// NDP: the address asked for, and the guest's address it asked from.
	ndp         bool
	target, src netip.Addr
}

// absentKey is what the slow goroutine looks a peer up by: its address,
// or its MAC.
type absentKey struct {
	ip  netip.Addr
	mac [6]byte
}

func (k absentKey) valid() bool { return k.ip.IsValid() || k.mac != [6]byte{} }

// pendingFrame is a frame for a MAC the directory did not know.
type pendingFrame struct {
	mac   [6]byte
	frame []byte
	off   virtio.Offload
}

// absentFor is how long the slow goroutine takes an address it found no
// one at as still empty, so that a guest sending to a peer that has gone
// has the network read again once in a while, not for every frame.
const absentFor = 50 * time.Millisecond

const (
	etherIPv4 = 0x0800
	etherARP  = 0x0806
	etherIPv6 = 0x86dd
	arpLen    = 28

	ipv6Header = 40
	protoICMP6 = 58
	// ICMPv6 types the router acts on.
	icmp6NeighSolicit   = 135
	icmp6NeighAdvertise = 136
	naLen               = 32 // with the target's link-layer address
)

var broadcast = [6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// multicast says whether frames for dst go to every peer: broadcast, and
// IPv4 or IPv6 multicast in frames of their type.
func multicast(dst [6]byte, typ uint16) bool {
	return dst == broadcast ||
		typ == etherIPv4 && dst[0] == 0x01 && dst[1] == 0x00 && dst[2] == 0x5e ||
		typ == etherIPv6 && dst[0] == 0x33 && dst[1] == 0x33
}

// Start starts the goroutine that answers the guest's ARP requests and
// neighbour solicitations, and sends its frames for MACs the directory did
// not know.
func (r *Router) Start() {
	r.answers = make(chan answer, 64)
	r.pending = make(chan pendingFrame, 64)
	r.absent = map[absentKey]time.Time{}
	r.done = make(chan struct{})
	r.wg.Add(1)
	go r.slow()
}

// Close stops the router. Frames that arrive after it are dropped.
func (r *Router) Close() {
	r.closeOnce.Do(func() {
		close(r.done)
		r.wg.Wait()
	})
}

// Stats summarises what the router did.
func (r *Router) Stats() string {
	return fmt.Sprintf("network %s: %d frames to the gateway, %d to peers, %d flooded, %d from peers, %d ARP/NDP answers, %d dropped, %d refused from peers",
		r.Self.Addr(), r.toLocal.Load(), r.toPeers.Load(), r.flooded.Load(), r.fromPeers.Load(), r.answered.Load(), r.dropped.Load(), r.refused.Load())
}

// FromGuest routes a frame the guest sent. It runs on the vCPU thread.
func (r *Router) FromGuest(frame []byte, off virtio.Offload) {
	if len(frame) < 14 {
		r.local(frame)
		return
	}
	dst, src := [6]byte(frame[0:6]), [6]byte(frame[6:12])
	typ := binary.BigEndian.Uint16(frame[12:14])
	switch typ {
	case etherARP:
		r.fromGuestARP(frame)
		return
	case etherIPv4:
	case etherIPv6:
		if !r.Gateway6.IsValid() {
			r.local(frame)
			return
		}
		if dst != r.GatewayMAC && src == r.Self.MAC && multicast(dst, typ) && r.fromGuestNDP(frame) {
			return
		}
	default:
		// The local stack takes IP and ARP alone, and drops the rest.
		r.local(frame)
		return
	}
	switch {
	case dst == r.GatewayMAC:
		r.local(frame)
	case src != r.Self.MAC, r.Isolated:
		r.dropped.Add(1)
	case multicast(dst, typ):
		peers := r.Dir.Peers()
		for i, p := range peers {
			f := frame
			if i < len(peers)-1 {
				f = bytes.Clone(frame)
			}
			r.Links.Send(p, f, off)
		}
		r.flooded.Add(1)
	default:
		// Only a guest that asked for one has a MAC its address did not
		// make.
		var p Peer
		ok := false
		if ours(dst) || r.Dir.ForeignMACs() {
			p, ok = r.Dir.LookupMAC(dst)
		}
		if !ok {
			select {
			case r.pending <- pendingFrame{dst, frame, off}:
			default:
				r.dropped.Add(1)
			}
			return
		}
		r.Links.Send(p, frame, off)
		r.toPeers.Add(1)
	}
}

// FromGuestParts is FromGuest for a frame still in the guest's buffers, as
// parts valid only during the call. An IP frame for the gateway, or one of
// a type no peer takes, goes to LocalParts, which copies it once; the rest
// are joined into a slice of their own and routed by FromGuest.
func (r *Router) FromGuestParts(parts [][]byte, off virtio.Offload) {
	var h [14]byte
	n := 0
	for _, p := range parts {
		n += copy(h[n:], p)
		if n == len(h) {
			break
		}
	}
	if r.LocalParts != nil && n == len(h) {
		typ := binary.BigEndian.Uint16(h[12:14])
		routed := typ == etherIPv4 || typ == etherIPv6 && r.Gateway6.IsValid()
		if typ != etherARP && (!routed || [6]byte(h[0:6]) == r.GatewayMAC) {
			r.toLocal.Add(1)
			r.LocalParts(parts)
			return
		}
	}
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	frame := virtio.GetFrame(size)[:0]
	for _, p := range parts {
		frame = append(frame, p...)
	}
	r.FromGuest(frame, off)
}

func (r *Router) local(frame []byte) {
	r.toLocal.Add(1)
	r.Local(frame)
}

// fromGuestARP handles the guest's ARP: for the gateway, the local stack
// answers; for a peer, the router does.
func (r *Router) fromGuestARP(frame []byte) {
	a := frame[14:]
	if len(a) < arpLen || binary.BigEndian.Uint16(a[0:2]) != 1 || binary.BigEndian.Uint16(a[2:4]) != etherIPv4 || a[4] != 6 || a[5] != 4 {
		r.dropped.Add(1)
		return
	}
	op := binary.BigEndian.Uint16(a[6:8])
	tpa := netip.AddrFrom4([4]byte(a[24:28]))
	switch {
	case [6]byte(frame[0:6]) == r.GatewayMAC, tpa == r.Gateway:
		// The gateway's: a request for it, or the guest's answer to the
		// stack's request for the guest.
		r.local(frame)
	case op != 1 || [6]byte(a[8:14]) != r.Self.MAC || [6]byte(frame[6:12]) != r.Self.MAC, tpa == r.Self.IP:
		// Not a request of its own, or gratuitous, for itself.
		r.dropped.Add(1)
	default:
		req := answer{spa: [4]byte(a[14:18])}
		if p, ok := r.Dir.Lookup(tpa); ok && p.IP == tpa {
			req.peer = p
		} else {
			// Perhaps a guest that joined since the directory was read, as
			// one does when a client learns its address from Docker's API
			// and connects at once. The guest would ask again only a
			// second later: the goroutine reads the network again now.
			req.await = absentKey{ip: tpa}
		}
		r.answer(req)
	}
}

// answer hands req to the slow goroutine, or drops it.
func (r *Router) answer(req answer) {
	select {
	case r.answers <- req:
	default:
		r.dropped.Add(1)
	}
}

// fromGuestNDP handles the guest's IPv6 multicast for the neighbour
// discovery and multicast listener protocols, and says whether it did:
// other multicast is flooded. A solicitation for the gateway goes to the
// local stack, and one for a peer is answered as ARP is; the rest of the
// two protocols is dropped.
func (r *Router) fromGuestNDP(frame []byte) bool {
	ip := frame[14:]
	if len(ip) < ipv6Header || ip[0]>>4 != 6 {
		r.dropped.Add(1)
		return true
	}
	end := ipv6Header + int(binary.BigEndian.Uint16(ip[4:6]))
	if end > len(ip) {
		r.dropped.Add(1)
		return true
	}
	ip = ip[:end]
	next, off := ip[6], ipv6Header
	if next == 0 {
		// Hop-by-hop options, which multicast listener messages carry.
		if len(ip) < off+8 {
			r.dropped.Add(1)
			return true
		}
		next, off = ip[off], off+(int(ip[off+1])+1)*8
	}
	if next != protoICMP6 || len(ip) < off+4 {
		return false
	}
	icmp := ip[off:]
	switch typ := icmp[0]; {
	case typ == icmp6NeighSolicit:
	case typ >= 130 && typ <= 137 || typ == 143:
		// Multicast listener queries, reports and done; router
		// solicitations and advertisements; advertisements nobody asked
		// for; redirects; listener reports, version 2.
		r.dropped.Add(1)
		return true
	default:
		return false
	}
	if len(icmp) < 24 || ip[7] != 255 || icmp[1] != 0 {
		r.dropped.Add(1)
		return true
	}
	src := netip.AddrFrom16([16]byte(ip[8:24]))
	target := netip.AddrFrom16([16]byte(icmp[8:24]))
	switch {
	case target == r.Gateway6:
		r.local(frame)
		return true
	case src.IsUnspecified(), target == r.Self.IPv6, target == linkLocal(r.Self.MAC):
		// Duplicate address detection, or the guest asking for itself.
		r.dropped.Add(1)
		return true
	}
	req := answer{ndp: true, target: target, src: src}
	if mac, ok := macOfLinkLocal(target); ok {
		if p, ok := r.Dir.LookupMAC(mac); ok {
			req.peer = p
		} else {
			req.await = absentKey{mac: mac}
		}
	} else if p, ok := r.Dir.Lookup(target); ok && p.IPv6 == target {
		req.peer = p
	} else {
		req.await = absentKey{ip: target}
	}
	r.answer(req)
	return true
}

// slow answers the guest's ARP requests and neighbour solicitations for
// peers, and sends its frames for MACs the directory did not know, which
// FromGuest cannot do on the vCPU thread: Deliver and Await may not be
// called there.
func (r *Router) slow() {
	defer r.wg.Done()
	for {
		select {
		case req := <-r.answers:
			if req.await.valid() {
				p, ok := r.await(req.await)
				if !ok || req.await.ip.IsValid() && p.IP != req.await.ip && p.IPv6 != req.await.ip {
					r.dropped.Add(1)
					continue
				}
				req.peer = p
			}
			if req.ndp {
				r.Deliver(neighbourAdvert(r.Self.MAC, req.peer.MAC, req.target, req.src), virtio.Offload{})
			} else {
				r.Deliver(arpReply(r.Self.MAC, req), virtio.Offload{})
			}
			r.answered.Add(1)
		case f := <-r.pending:
			var p Peer
			ok := false
			if ours(f.mac) || r.Dir.ForeignMACs() {
				p, ok = r.await(absentKey{mac: f.mac})
			}
			if !ok {
				if p, ok = r.dstPeer(f.frame); ok {
					copy(f.frame[0:6], p.MAC[:])
				}
			}
			if !ok {
				r.dropped.Add(1)
				continue
			}
			r.Links.Send(p, f.frame, f.off)
			r.toPeers.Add(1)
		case <-r.done:
			return
		}
	}
}

// dstPeer is the peer at the destination address of an IP frame for a MAC
// no guest has. Once guests may ask for MACs, an address given another
// guest may have a MAC other than the one a peer's neighbour cache keeps
// for it, until the peer asks again; its frames go to the address.
// Link-local addresses are left: their MACs make them.
func (r *Router) dstPeer(frame []byte) (Peer, bool) {
	var dst netip.Addr
	switch binary.BigEndian.Uint16(frame[12:14]) {
	case etherIPv4:
		if len(frame) < 14+20 {
			return Peer{}, false
		}
		dst = netip.AddrFrom4([4]byte(frame[14+16 : 14+20]))
	case etherIPv6:
		if len(frame) < 14+ipv6Header {
			return Peer{}, false
		}
		dst = netip.AddrFrom16([16]byte(frame[14+24 : 14+40]))
	default:
		return Peer{}, false
	}
	if !dst.IsGlobalUnicast() || dst == r.Self.IP || dst == r.Self.IPv6 {
		return Peer{}, false
	}
	p, ok := r.Dir.Lookup(dst)
	if !ok {
		p, ok = r.await(absentKey{ip: dst})
	}
	if !ok || p.IP != dst && p.IPv6 != dst {
		return Peer{}, false
	}
	return p, true
}

// await is Dir.Await or Dir.AwaitMAC, but for a peer it found no one at
// lately.
func (r *Router) await(k absentKey) (Peer, bool) {
	now := time.Now()
	if t, ok := r.absent[k]; ok && now.Sub(t) < absentFor {
		return Peer{}, false
	}
	var p Peer
	var ok bool
	if k.ip.IsValid() {
		p, ok = r.Dir.Await(k.ip)
	} else {
		p, ok = r.Dir.AwaitMAC(k.mac)
	}
	if !ok {
		if len(r.absent) >= 64 {
			clear(r.absent)
		}
		r.absent[k] = now
		return Peer{}, false
	}
	delete(r.absent, k)
	return p, true
}

// neighbourAdvert is the solicited advertisement a peer with MAC mac would
// send the guest with MAC to, for its address target, to the guest's
// address dst.
func neighbourAdvert(to, mac [6]byte, target, dst netip.Addr) []byte {
	f := make([]byte, 14+ipv6Header+naLen)
	copy(f[0:6], to[:])
	copy(f[6:12], mac[:])
	binary.BigEndian.PutUint16(f[12:], etherIPv6)
	ip := f[14:]
	ip[0] = 0x60
	binary.BigEndian.PutUint16(ip[4:], naLen)
	ip[6], ip[7] = protoICMP6, 255
	t, d := target.As16(), dst.As16()
	copy(ip[8:24], t[:])
	copy(ip[24:40], d[:])
	icmp := ip[ipv6Header:]
	icmp[0] = icmp6NeighAdvertise
	icmp[4] = 0x60 // solicited, override
	copy(icmp[8:24], t[:])
	icmp[24], icmp[25] = 2, 1 // the target's link-layer address, 8 bytes
	copy(icmp[26:32], mac[:])
	binary.BigEndian.PutUint16(icmp[2:], icmp6Checksum(ip[8:24], ip[24:40], icmp))
	return f
}

// icmp6Checksum is the checksum of ICMPv6 message msg, its own checksum
// zero, from src to dst.
func icmp6Checksum(src, dst, msg []byte) uint16 {
	var sum uint32
	add := func(b []byte) {
		for i := 0; i+1 < len(b); i += 2 {
			sum += uint32(b[i])<<8 | uint32(b[i+1])
		}
		if len(b)%2 == 1 {
			sum += uint32(b[len(b)-1]) << 8
		}
	}
	add(src)
	add(dst)
	sum += uint32(len(msg)) + protoICMP6
	add(msg)
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}

// arpReply is the ARP reply req's peer would send the guest with MAC to.
func arpReply(to [6]byte, req answer) []byte {
	f := make([]byte, 14+arpLen)
	copy(f[0:6], to[:])
	copy(f[6:12], req.peer.MAC[:])
	binary.BigEndian.PutUint16(f[12:], etherARP)
	a := f[14:]
	binary.BigEndian.PutUint16(a[0:], 1)
	binary.BigEndian.PutUint16(a[2:], etherIPv4)
	a[4], a[5] = 6, 4
	binary.BigEndian.PutUint16(a[6:], 2)
	copy(a[8:14], req.peer.MAC[:])
	ip := req.peer.IP.As4()
	copy(a[14:18], ip[:])
	copy(a[18:24], to[:])
	copy(a[24:28], req.spa[:])
	return f
}

// FromPeer delivers a frame from a peer to the guest: from the peer's own
// MAC, to the guest's, broadcast or multicast, with an offload that fits;
// IPv6 only on a network with IPv6.
func (r *Router) FromPeer(from Peer, frame []byte, off virtio.Offload) {
	if len(frame) < 14 || [6]byte(frame[6:12]) != from.MAC || !off.Fits(len(frame)) {
		r.refused.Add(1)
		return
	}
	dst, typ := [6]byte(frame[0:6]), binary.BigEndian.Uint16(frame[12:14])
	if dst != r.Self.MAC && !multicast(dst, typ) ||
		r.Isolated && typ != etherARP ||
		typ == etherIPv6 && !r.Gateway6.IsValid() {
		r.refused.Add(1)
		return
	}
	select {
	case <-r.done:
		return
	default:
	}
	r.fromPeers.Add(1)
	r.Deliver(frame, off)
}
