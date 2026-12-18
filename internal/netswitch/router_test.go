package netswitch

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/virtio"
)

var (
	gwIP   = netip.MustParseAddr("172.18.0.1")
	selfIP = netip.MustParseAddr("172.18.0.2")
	peerIP = netip.MustParseAddr("172.18.0.3")
	peer2  = netip.MustParseAddr("172.18.0.4")
)

// fakeDir is a Directory over a set of peers, by the address their MAC
// follows from, counting misses. Peers in later have joined since it was
// read: Await finds them, Lookup does not.
type fakeDir struct {
	mu     sync.Mutex
	peers  map[netip.Addr]Peer
	later  map[netip.Addr]Peer
	misses int
	awaits int
}

func newFakeDir(ips ...netip.Addr) *fakeDir {
	d := &fakeDir{peers: map[netip.Addr]Peer{}, later: map[netip.Addr]Peer{}}
	for _, ip := range ips {
		d.peers[ip] = Peer{Container: "c-" + ip.String(), IP: ip, MAC: MAC(ip)}
	}
	return d
}

// find is the peer in d.peers that match says is the one; d.mu is held.
func (d *fakeDir) find(match func(Peer) bool) (Peer, bool) {
	for _, p := range d.peers {
		if match(p) {
			return p, true
		}
	}
	return Peer{}, false
}

func byAddr(ip netip.Addr) func(Peer) bool {
	return func(p Peer) bool { return p.IP == ip || p.IPv6 == ip }
}

func byMAC(mac [6]byte) func(Peer) bool { return func(p Peer) bool { return p.MAC == mac } }

func (d *fakeDir) lookup(match func(Peer) bool) (Peer, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, ok := d.find(match)
	if !ok {
		d.misses++
	}
	return p, ok
}

func (d *fakeDir) await(match func(Peer) bool) (Peer, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.awaits++
	for k, p := range d.later {
		d.peers[k] = p
	}
	clear(d.later)
	return d.find(match)
}

func (d *fakeDir) Lookup(ip netip.Addr) (Peer, bool)  { return d.lookup(byAddr(ip)) }
func (d *fakeDir) Await(ip netip.Addr) (Peer, bool)   { return d.await(byAddr(ip)) }
func (d *fakeDir) LookupMAC(mac [6]byte) (Peer, bool) { return d.lookup(byMAC(mac)) }
func (d *fakeDir) AwaitMAC(mac [6]byte) (Peer, bool)  { return d.await(byMAC(mac)) }

func (d *fakeDir) ForeignMACs() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, p := range d.peers {
		if !ours(p.MAC) {
			return true
		}
	}
	return false
}

func (d *fakeDir) counts() (misses, awaits int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.misses, d.awaits
}

func (d *fakeDir) Peers() []Peer {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ps []Peer
	for _, p := range d.peers {
		ps = append(ps, p)
	}
	return ps
}

// sent is one frame a fakeLinks was given.
type sent struct {
	to    Peer
	frame []byte
	off   virtio.Offload
}

type fakeLinks struct {
	mu   sync.Mutex
	sent []sent
}

func (l *fakeLinks) Send(p Peer, frame []byte, off virtio.Offload) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, sent{p, frame, off})
}

func (l *fakeLinks) take() []sent {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.sent
	l.sent = nil
	return s
}

// testRouter is a router with fakes all round. Deliver panics while
// FromGuest runs, as a device's Recv must never deliver.
type testRouter struct {
	*Router
	dir       *fakeDir
	links     *fakeLinks
	inGuest   atomic.Bool
	mu        sync.Mutex
	local     [][]byte
	delivered chan []byte
	offs      chan virtio.Offload
}

func newTestRouter(t *testing.T, peers ...netip.Addr) *testRouter {
	tr := &testRouter{dir: newFakeDir(peers...), links: &fakeLinks{}, delivered: make(chan []byte, 16), offs: make(chan virtio.Offload, 16)}
	tr.Router = &Router{
		Self: Peer{Container: "self", IP: selfIP, MAC: MAC(selfIP)}, Gateway: gwIP, GatewayMAC: MAC(gwIP),
		Local: func(f []byte) {
			tr.mu.Lock()
			tr.local = append(tr.local, f)
			tr.mu.Unlock()
		},
		Deliver: func(f []byte, off virtio.Offload) {
			if tr.inGuest.Load() {
				panic("Deliver called from FromGuest")
			}
			tr.delivered <- f
			tr.offs <- off
		},
		Dir: tr.dir, Links: tr.links,
	}
	tr.Start()
	t.Cleanup(tr.Close)
	return tr
}

func (tr *testRouter) fromGuest(f []byte, off virtio.Offload) {
	tr.inGuest.Store(true)
	defer tr.inGuest.Store(false)
	tr.FromGuest(f, off)
}

func (tr *testRouter) takeLocal() [][]byte {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	l := tr.local
	tr.local = nil
	return l
}

func ether(dst, src [6]byte, typ uint16, payload []byte) []byte {
	f := make([]byte, 14, 14+len(payload))
	copy(f[0:], dst[:])
	copy(f[6:], src[:])
	binary.BigEndian.PutUint16(f[12:], typ)
	return append(f, payload...)
}

func arpPacket(op uint16, sha [6]byte, spa netip.Addr, tha [6]byte, tpa netip.Addr) []byte {
	a := make([]byte, arpLen)
	binary.BigEndian.PutUint16(a[0:], 1)
	binary.BigEndian.PutUint16(a[2:], etherIPv4)
	a[4], a[5] = 6, 4
	binary.BigEndian.PutUint16(a[6:], op)
	copy(a[8:], sha[:])
	s, tp := spa.As4(), tpa.As4()
	copy(a[14:], s[:])
	copy(a[18:], tha[:])
	copy(a[24:], tp[:])
	return a
}

func ipv4Packet(n int) []byte { return make([]byte, n) }

func TestRouterARP(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	self := tr.Self.MAC

	// For a peer: answered by the router, with the peer's MAC, from a
	// goroutine of its own.
	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, peerIP)), virtio.Offload{})
	select {
	case f := <-tr.delivered:
		<-tr.offs
		a := f[14:]
		if [6]byte(f[0:6]) != self || [6]byte(f[6:12]) != MAC(peerIP) || binary.BigEndian.Uint16(a[6:]) != 2 ||
			[6]byte(a[8:14]) != MAC(peerIP) || netip.AddrFrom4([4]byte(a[14:18])) != peerIP ||
			[6]byte(a[18:24]) != self || netip.AddrFrom4([4]byte(a[24:28])) != selfIP {
			t.Errorf("ARP reply % x", f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ARP reply")
	}

	// For the gateway, and the guest's answer to the stack: the stack's.
	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, gwIP)), virtio.Offload{})
	tr.fromGuest(ether(MAC(gwIP), self, etherARP, arpPacket(2, self, selfIP, MAC(gwIP), gwIP)), virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 2 {
		t.Errorf("%d ARP frames to the stack, want 2", len(l))
	}

	// For an unknown address, for itself, and one claiming another MAC:
	// dropped; the unknown one looked for again, off the vCPU thread.
	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, peer2)), virtio.Offload{})
	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, selfIP)), virtio.Offload{})
	other := MAC(peer2)
	tr.fromGuest(ether(broadcast, other, etherARP, arpPacket(1, other, selfIP, [6]byte{}, peerIP)), virtio.Offload{})
	tr.fromGuest(ether(broadcast, self, etherARP, []byte{1, 2, 3}), virtio.Offload{})
	select {
	case f := <-tr.delivered:
		t.Errorf("answered % x", f)
	case <-time.After(100 * time.Millisecond):
	}
	if m, a := tr.dir.counts(); m != 1 || a != 1 || tr.dropped.Load() != 4 || len(tr.takeLocal()) != 0 || len(tr.links.take()) != 0 {
		t.Errorf("misses %d awaits %d dropped %d", m, a, tr.dropped.Load())
	}
}

// A guest that joined since the directory was read is answered at once,
// not when the guest asks again a second later.
func TestRouterARPLateJoiner(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	self := tr.Self.MAC
	tr.dir.mu.Lock()
	tr.dir.later[peer2] = Peer{Container: "late", IP: peer2, MAC: MAC(peer2)}
	tr.dir.mu.Unlock()
	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, peer2)), virtio.Offload{})
	select {
	case f := <-tr.delivered:
		<-tr.offs
		a := f[14:]
		if [6]byte(f[6:12]) != MAC(peer2) || [6]byte(a[8:14]) != MAC(peer2) || netip.AddrFrom4([4]byte(a[14:18])) != peer2 {
			t.Errorf("ARP reply % x", f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ARP reply for the late joiner")
	}
	if m, a := tr.dir.counts(); m != 1 || a != 1 {
		t.Errorf("misses %d awaits %d", m, a)
	}
	// Known now: Lookup answers, with no Await.
	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, peer2)), virtio.Offload{})
	<-tr.delivered
	<-tr.offs
	if m, a := tr.dir.counts(); m != 1 || a != 1 {
		t.Errorf("then misses %d awaits %d", m, a)
	}
}

func TestRouterFromGuest(t *testing.T) {
	tr := newTestRouter(t, peerIP, peer2)
	self := tr.Self.MAC
	off := virtio.Offload{NeedsCsum: true, Start: 34, Offset: 16}

	// To a peer, with its offload.
	tr.fromGuest(ether(MAC(peerIP), self, etherIPv4, ipv4Packet(60)), off)
	if s := tr.links.take(); len(s) != 1 || s[0].to.IP != peerIP || s[0].off != off {
		t.Fatalf("to a peer: %+v", s)
	}
	// To the gateway, and other ethertypes: the stack's.
	tr.fromGuest(ether(MAC(gwIP), self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest(ether(broadcast, self, 0x86dd, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest([]byte{1, 2, 3}, virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 3 {
		t.Errorf("%d frames to the stack, want 3", len(l))
	}
	// Broadcast and IPv4 multicast: to every peer, not the stack.
	tr.fromGuest(ether(broadcast, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest(ether([6]byte{0x01, 0, 0x5e, 0, 0, 0xfb}, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	if s := tr.links.take(); len(s) != 4 {
		t.Errorf("flooded to %d, want 2 peers twice", len(s))
	}
	if l := tr.takeLocal(); len(l) != 0 {
		t.Errorf("broadcast reached the stack")
	}
	// Spoofed source MAC, an unknown peer, a MAC no address made, IPv6
	// multicast: dropped.
	tr.fromGuest(ether(MAC(peerIP), MAC(peer2), etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest(ether(MAC(netip.MustParseAddr("172.18.0.9")), self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest(ether([6]byte{0x0e, 1, 2, 3, 4, 5}, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest(ether([6]byte{0x33, 0x33, 0, 0, 0, 1}, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	// The unknown peer's, once the directory has been read again.
	for deadline := time.Now().Add(5 * time.Second); tr.dropped.Load() < 4 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if s := tr.links.take(); len(s) != 0 || tr.dropped.Load() != 4 {
		t.Errorf("sent %d, dropped %d", len(s), tr.dropped.Load())
	}
	if m, a := tr.dir.counts(); m != 1 || a != 1 {
		t.Errorf("misses %d awaits %d", m, a)
	}
	// Again at once: the address was found empty lately, and is not
	// looked for again.
	tr.fromGuest(ether(MAC(netip.MustParseAddr("172.18.0.9")), self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	for deadline := time.Now().Add(5 * time.Second); tr.dropped.Load() < 5 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if m, a := tr.dir.counts(); m != 2 || a != 1 || tr.dropped.Load() != 5 {
		t.Errorf("again: misses %d awaits %d dropped %d", m, a, tr.dropped.Load())
	}
}

// A frame for a guest that joined since the directory was read, at an
// address whose MAC the guest knew, goes to it, with its offload.
func TestRouterFromGuestLateJoiner(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	tr.dir.mu.Lock()
	tr.dir.later[peer2] = Peer{Container: "late", IP: peer2, MAC: MAC(peer2)}
	tr.dir.mu.Unlock()
	off := virtio.Offload{NeedsCsum: true, Start: 34, Offset: 16}
	tr.fromGuest(ether(MAC(peer2), tr.Self.MAC, etherIPv4, ipv4Packet(60)), off)
	var s []sent
	for deadline := time.Now().Add(5 * time.Second); len(s) == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
		s = tr.links.take()
	}
	if len(s) != 1 || s[0].to.Container != "late" || s[0].off != off || tr.dropped.Load() != 0 {
		t.Errorf("sent %+v, dropped %d", s, tr.dropped.Load())
	}
}

// An isolated router, as enable_icc=false makes one, carries no IPv4
// between the guest and its peers, but ARP still, and the gateway's
// traffic.
func TestRouterIsolated(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	tr.Isolated = true
	self := tr.Self.MAC
	tr.fromGuest(ether(MAC(peerIP), self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.fromGuest(ether(broadcast, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	if s := tr.links.take(); len(s) != 0 || tr.dropped.Load() != 2 {
		t.Errorf("to peers: sent %d, dropped %d", len(s), tr.dropped.Load())
	}
	tr.fromGuest(ether(MAC(gwIP), self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 1 {
		t.Errorf("%d frames to the gateway, want 1", len(l))
	}

	from := Peer{Container: "c", IP: peerIP, MAC: MAC(peerIP)}
	tr.FromPeer(from, ether(self, from.MAC, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.FromPeer(from, ether(broadcast, from.MAC, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	if len(tr.delivered) != 0 || tr.refused.Load() != 2 {
		t.Errorf("from a peer: delivered %d, refused %d", len(tr.delivered), tr.refused.Load())
	}
	tr.FromPeer(from, ether(broadcast, from.MAC, etherARP, make([]byte, arpLen)), virtio.Offload{})
	select {
	case <-tr.delivered:
		<-tr.offs
	case <-time.After(time.Second):
		t.Fatal("ARP from a peer not delivered")
	}
}

func TestRouterFromPeer(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	from := Peer{Container: "c", IP: peerIP, MAC: MAC(peerIP)}
	off := virtio.Offload{NeedsCsum: true, Start: 34, Offset: 6}

	tr.FromPeer(from, ether(tr.Self.MAC, from.MAC, etherIPv4, ipv4Packet(60)), off)
	tr.FromPeer(from, ether(broadcast, from.MAC, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.FromPeer(from, ether([6]byte{0x01, 0, 0x5e, 1, 2, 3}, from.MAC, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	for i := range 3 {
		select {
		case <-tr.delivered:
			if o := <-tr.offs; i == 0 && o != off {
				t.Errorf("offload %+v", o)
			}
		case <-time.After(time.Second):
			t.Fatalf("frame %d not delivered", i)
		}
	}
	// From another MAC, to another guest, an offload past the frame, a
	// runt: refused.
	tr.FromPeer(from, ether(tr.Self.MAC, MAC(peer2), etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.FromPeer(from, ether(MAC(peer2), from.MAC, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	tr.FromPeer(from, ether(tr.Self.MAC, from.MAC, etherIPv4, ipv4Packet(10)), virtio.Offload{NeedsCsum: true, Start: 20, Offset: 6})
	tr.FromPeer(from, []byte{1}, virtio.Offload{})
	if len(tr.delivered) != 0 || tr.refused.Load() != 4 {
		t.Errorf("delivered %d, refused %d", len(tr.delivered), tr.refused.Load())
	}
}

// A peer with a MAC it asked for, not one its address makes: ARP answers
// with it, frames to it reach it, and a frame to a MAC no guest has is
// still dropped, once looked for.
func TestRouterForeignMAC(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	self := tr.Self.MAC
	chosen := [6]byte{0x02, 0, 0, 0xaa, 0xbb, 0xcc}
	tr.dir.mu.Lock()
	tr.dir.peers[peer2] = Peer{Container: "c-chosen", IP: peer2, MAC: chosen}
	tr.dir.mu.Unlock()

	tr.fromGuest(ether(broadcast, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, peer2)), virtio.Offload{})
	select {
	case f := <-tr.delivered:
		<-tr.offs
		if a := f[14:]; [6]byte(a[8:14]) != chosen || netip.AddrFrom4([4]byte(a[14:18])) != peer2 {
			t.Errorf("ARP reply % x", f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ARP reply")
	}

	tr.fromGuest(ether(chosen, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	if s := tr.links.take(); len(s) != 1 || s[0].to.Container != "c-chosen" {
		t.Errorf("to the chosen MAC: %+v", s)
	}
	tr.fromGuest(ether([6]byte{0x0e, 1, 2, 3, 4, 5}, self, etherIPv4, ipv4Packet(60)), virtio.Offload{})
	for deadline := time.Now().Add(5 * time.Second); tr.dropped.Load() < 1 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if s := tr.links.take(); len(s) != 0 || tr.dropped.Load() != 1 {
		t.Errorf("unknown MAC: sent %d, dropped %d", len(s), tr.dropped.Load())
	}
	if m, a := tr.dir.counts(); m != 1 || a != 1 {
		t.Errorf("misses %d awaits %d, want the unknown MAC looked for", m, a)
	}
}

// A frame for a MAC no guest has, to a peer's address, as a neighbour
// cache keeps for an address given a guest with another MAC since: to
// that peer, its MAC put right. Not to the stack, not for itself.
func TestRouterStaleMAC(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	self := tr.Self.MAC
	to := func(ip netip.Addr) []byte {
		p := ipv4Packet(60)
		copy(p[16:20], ip.AsSlice())
		return p
	}
	for _, stale := range [][6]byte{{0x02, 0, 0, 0x11, 0x22, 0x33}, MAC(peer2)} {
		tr.fromGuest(ether(stale, self, etherIPv4, to(peerIP)), virtio.Offload{})
		var s []sent
		for deadline := time.Now().Add(5 * time.Second); len(s) == 0 && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
			s = tr.links.take()
		}
		if len(s) != 1 || s[0].to.IP != peerIP || [6]byte(s[0].frame[0:6]) != MAC(peerIP) {
			t.Errorf("stale %x: %+v", stale, s)
		}
	}
	tr.fromGuest(ether([6]byte{0x02, 0, 0, 0x11, 0x22, 0x33}, self, etherIPv4, to(selfIP)), virtio.Offload{})
	tr.fromGuest(ether([6]byte{0x02, 0, 0, 0x11, 0x22, 0x33}, self, etherIPv4, to(netip.MustParseAddr("172.18.0.9"))), virtio.Offload{})
	for deadline := time.Now().Add(5 * time.Second); tr.dropped.Load() < 2 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if s := tr.links.take(); len(s) != 0 || tr.dropped.Load() != 2 {
		t.Errorf("sent %+v, dropped %d", s, tr.dropped.Load())
	}
}

func TestMAC(t *testing.T) {
	m := MAC(netip.MustParseAddr("172.18.0.10"))
	if MACString(m) != "02:42:ac:12:00:0a" {
		t.Errorf("MAC %s", MACString(m))
	}
	if m := MAC(netip.MustParseAddr("::ffff:172.18.0.10")); MACString(m) != "02:42:ac:12:00:0a" {
		t.Errorf("mapped: MAC %s", MACString(m))
	}
	m = MAC(netip.MustParseAddr("fd2b:e712:a82f:1::1:2"))
	if MACString(m) != "02:42:00:01:00:02" {
		t.Errorf("IPv6: MAC %s", MACString(m))
	}
	ll := linkLocal(m)
	if ll.String() != "fe80::42:ff:fe01:2" {
		t.Errorf("link-local %s", ll)
	}
	if back, ok := macOfLinkLocal(ll); !ok || back != m {
		t.Errorf("back to %s %v", MACString(back), ok)
	}
	for _, s := range []string{"fe80::1", "fd00::42:1ff:fe01:2", "172.18.0.1"} {
		if _, ok := macOfLinkLocal(netip.MustParseAddr(s)); ok {
			t.Errorf("%s made a MAC", s)
		}
	}
}

// FromGuestParts hands IPv4 frames for the gateway, and types no peer
// takes, to LocalParts, and joins the rest for FromGuest.
func TestRouterFromGuestParts(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	var local [][]byte
	tr.LocalParts = func(parts [][]byte) {
		var f []byte
		for _, p := range parts {
			f = append(f, p...)
		}
		local = append(local, f)
	}
	self := tr.Self.MAC
	split := func(f []byte) [][]byte { return [][]byte{f[:3], f[3:13], f[13:]} }
	off := virtio.Offload{NeedsCsum: true, Start: 34, Offset: 16}

	toGW := ether(MAC(gwIP), self, etherIPv4, ipv4Packet(60))
	ipv6 := ether(broadcast, self, 0x86dd, ipv4Packet(60))
	tr.FromGuestParts(split(toGW), virtio.Offload{})
	tr.FromGuestParts(split(ipv6), virtio.Offload{})
	if len(local) != 2 || !bytes.Equal(local[0], toGW) || !bytes.Equal(local[1], ipv6) {
		t.Fatalf("to LocalParts: %d frames", len(local))
	}

	toPeer := ether(MAC(peerIP), self, etherIPv4, ipv4Packet(60))
	tr.FromGuestParts(split(toPeer), off)
	if s := tr.links.take(); len(s) != 1 || !bytes.Equal(s[0].frame, toPeer) || s[0].off != off {
		t.Fatalf("to a peer: %+v", s)
	}
	// Short frames and ARP go the way FromGuest sends them.
	tr.FromGuestParts([][]byte{{1, 2}, {3}}, virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 1 || !bytes.Equal(l[0], []byte{1, 2, 3}) {
		t.Errorf("short frame to Local: %q", l)
	}
	if len(local) != 2 {
		t.Errorf("%d frames to LocalParts, want 2", len(local))
	}
}

// A flooded frame goes to each peer as a frame of its own, since each link
// gives its frame back to the pool once written.
func TestRouterFloodCopies(t *testing.T) {
	tr := newTestRouter(t, peerIP, peer2)
	frame := ether(broadcast, tr.Self.MAC, etherIPv4, ipv4Packet(60))
	want := bytes.Clone(frame)
	tr.fromGuest(frame, virtio.Offload{})
	s := tr.links.take()
	if len(s) != 2 || !bytes.Equal(s[0].frame, want) || !bytes.Equal(s[1].frame, want) {
		t.Fatalf("flooded %+v", s)
	}
	if &s[0].frame[0] == &s[1].frame[0] {
		t.Error("two links share a frame")
	}
}
