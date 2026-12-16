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
//   - Broadcast and IPv4 multicast frames go to every live peer, as a
//     bridge floods them, and not to the local stack, which takes none.
//   - Frames for a peer's MAC go to that peer, if it is live, and only if
//     the guest sent them from its own MAC. One for an address the
//     directory does not know yet goes once a fresh reading finds a peer
//     there: the MAC follows from the address, so a guest that knew it
//     sends to a peer that reuses the address without asking ARP first.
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

// MACString formats a MAC address as Docker does.
func MACString(m [6]byte) string {
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", m[0], m[1], m[2], m[3], m[4], m[5])
}

// ipOfMAC is the address MAC derived m from, if it was.
func ipOfMAC(m []byte) (netip.Addr, bool) {
	if m[0] != 0x02 || m[1] != 0x42 {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4([4]byte{m[2], m[3], m[4], m[5]}), true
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
	// Gateway is the network's gateway, which the local stack answers at,
	// with GatewayMAC.
	Gateway    netip.Addr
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
	// Isolated routers carry no IPv4 between the guest and its peers, as
	// Docker's enable_icc=false drops it; ARP still passes.
	Isolated bool

	arp       chan arpRequest
	pending   chan pendingFrame
	absent    map[netip.Addr]time.Time // the slow goroutine's: see await
	done      chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once

	// Counters, for Stats.
	toLocal, toPeers, flooded, fromPeers, arpAnswered, dropped, refused atomic.Uint64
}

type arpRequest struct {
	peer  Peer
	sha   [6]byte
	spa   [4]byte
	await bool // peer.IP alone is known: look for it again
}

// pendingFrame is a frame for an address the directory did not know.
type pendingFrame struct {
	ip    netip.Addr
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
	arpLen    = 28
)

var broadcast = [6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// Start starts the goroutine that answers the guest's ARP requests, and
// sends its frames for addresses the directory did not know.
func (r *Router) Start() {
	r.arp = make(chan arpRequest, 64)
	r.pending = make(chan pendingFrame, 64)
	r.absent = map[netip.Addr]time.Time{}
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
	return fmt.Sprintf("network %s: %d frames to the gateway, %d to peers, %d flooded, %d from peers, %d ARP answers, %d dropped, %d refused from peers",
		r.Self.IP, r.toLocal.Load(), r.toPeers.Load(), r.flooded.Load(), r.fromPeers.Load(), r.arpAnswered.Load(), r.dropped.Load(), r.refused.Load())
}

// FromGuest routes a frame the guest sent. It runs on the vCPU thread.
func (r *Router) FromGuest(frame []byte, off virtio.Offload) {
	if len(frame) < 14 {
		r.local(frame)
		return
	}
	dst := [6]byte(frame[0:6])
	switch binary.BigEndian.Uint16(frame[12:14]) {
	case etherARP:
		r.fromGuestARP(frame)
		return
	case etherIPv4:
	default:
		// The local stack takes IPv4 and ARP alone, and drops the rest.
		r.local(frame)
		return
	}
	switch {
	case dst == r.GatewayMAC:
		r.local(frame)
	case [6]byte(frame[6:12]) != r.Self.MAC, r.Isolated:
		r.dropped.Add(1)
	case dst == broadcast || dst[0] == 0x01 && dst[1] == 0x00 && dst[2] == 0x5e:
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
		ip, ok := ipOfMAC(dst[:])
		if !ok {
			r.dropped.Add(1)
			return
		}
		p, ok := r.Dir.Lookup(ip)
		if !ok {
			select {
			case r.pending <- pendingFrame{ip, frame, off}:
			default:
				r.dropped.Add(1)
			}
			return
		}
		if p.MAC != dst {
			r.dropped.Add(1)
			return
		}
		r.Links.Send(p, frame, off)
		r.toPeers.Add(1)
	}
}

// FromGuestParts is FromGuest for a frame still in the guest's buffers, as
// parts valid only during the call. An IPv4 frame for the gateway, or one
// of a type no peer takes, goes to LocalParts, which copies it once; the
// rest are joined into a slice of their own and routed by FromGuest.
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
		if typ != etherARP && (typ != etherIPv4 || [6]byte(h[0:6]) == r.GatewayMAC) {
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
		req := arpRequest{sha: r.Self.MAC, spa: [4]byte(a[14:18])}
		if p, ok := r.Dir.Lookup(tpa); ok {
			req.peer = p
		} else {
			// Perhaps a guest that joined since the directory was read, as
			// one does when a client learns its address from Docker's API
			// and connects at once. The guest would ask again only a
			// second later: the goroutine reads the network again now.
			req.peer, req.await = Peer{IP: tpa}, true
		}
		select {
		case r.arp <- req:
		default:
			r.dropped.Add(1)
		}
	}
}

// slow answers the guest's ARP requests for peers, and sends its frames
// for addresses the directory did not know, which FromGuest cannot do on
// the vCPU thread: Deliver and Await may not be called there.
func (r *Router) slow() {
	defer r.wg.Done()
	for {
		select {
		case req := <-r.arp:
			if req.await {
				p, ok := r.await(req.peer.IP)
				if !ok {
					r.dropped.Add(1)
					continue
				}
				req.peer = p
			}
			r.Deliver(arpReply(req), virtio.Offload{})
			r.arpAnswered.Add(1)
		case f := <-r.pending:
			p, ok := r.await(f.ip)
			if !ok || p.MAC != [6]byte(f.frame[0:6]) {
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

// await is Dir.Await, but for an address it found no one at lately.
func (r *Router) await(ip netip.Addr) (Peer, bool) {
	now := time.Now()
	if t, ok := r.absent[ip]; ok && now.Sub(t) < absentFor {
		return Peer{}, false
	}
	p, ok := r.Dir.Await(ip)
	if !ok {
		if len(r.absent) >= 64 {
			clear(r.absent)
		}
		r.absent[ip] = now
		return Peer{}, false
	}
	delete(r.absent, ip)
	return p, true
}

// arpReply is the ARP reply req's peer would send.
func arpReply(req arpRequest) []byte {
	f := make([]byte, 14+arpLen)
	copy(f[0:6], req.sha[:])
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
	copy(a[18:24], req.sha[:])
	copy(a[24:28], req.spa[:])
	return f
}

// FromPeer delivers a frame from a peer to the guest: from the peer's own
// MAC, to the guest's, broadcast or multicast, with an offload that fits.
func (r *Router) FromPeer(from Peer, frame []byte, off virtio.Offload) {
	if len(frame) < 14 || [6]byte(frame[6:12]) != from.MAC || !off.Fits(len(frame)) {
		r.refused.Add(1)
		return
	}
	dst := [6]byte(frame[0:6])
	if dst != r.Self.MAC && dst != broadcast && !(dst[0] == 0x01 && dst[1] == 0x00 && dst[2] == 0x5e) ||
		r.Isolated && binary.BigEndian.Uint16(frame[12:14]) != etherARP {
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
