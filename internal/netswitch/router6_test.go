package netswitch

import (
	"encoding/binary"
	"net/netip"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/quasidock/runwhp/internal/virtio"
)

var (
	gw6    = netip.MustParseAddr("fd2b:e712:a82f::1")
	self6  = netip.MustParseAddr("fd2b:e712:a82f::2")
	peer6  = netip.MustParseAddr("fd2b:e712:a82f::3")
	peer26 = netip.MustParseAddr("fd2b:e712:a82f::4")
)

// newTestRouter6 is a router on a dual-stack network, with a peer at
// peerIP and peer6, or on a network without IPv4, with a peer at peer6.
func newTestRouter6(t *testing.T, noIPv4 bool) *testRouter {
	tr := newTestRouter(t)
	tr.Gateway6 = gw6
	tr.Self.IPv6 = self6
	p := Peer{Container: "c-peer", IP: peerIP, IPv6: peer6, MAC: MAC(peerIP)}
	if noIPv4 {
		tr.Gateway = netip.Addr{}
		tr.GatewayMAC = MAC(gw6)
		tr.Self.IP, tr.Self.MAC = netip.Addr{}, MAC(self6)
		p.IP, p.MAC = netip.Addr{}, MAC(peer6)
	}
	tr.dir.peers[p.Addr()] = p
	return tr
}

// solicitedNode is the solicited-node multicast address of ip, and its MAC.
func solicitedNode(ip netip.Addr) (netip.Addr, [6]byte) {
	a := ip.As16()
	m := netip.AddrFrom16([16]byte{0: 0xff, 1: 0x02, 11: 1, 12: 0xff, 13: a[13], 14: a[14], 15: a[15]})
	return m, [6]byte{0x33, 0x33, 0xff, a[13], a[14], a[15]}
}

// ipv6Packet is an IPv6 packet from src to dst with next header next and
// payload, hop limit 255.
func ipv6Packet(src, dst netip.Addr, next byte, payload []byte) []byte {
	p := make([]byte, ipv6Header, ipv6Header+len(payload))
	p[0] = 0x60
	binary.BigEndian.PutUint16(p[4:], uint16(len(payload)))
	p[6], p[7] = next, 255
	s, d := src.As16(), dst.As16()
	copy(p[8:], s[:])
	copy(p[24:], d[:])
	return append(p, payload...)
}

// solicit is the frame a guest with MAC from sends from address src to
// learn target's MAC.
func solicit(from [6]byte, src, target netip.Addr) []byte {
	dst, mac := solicitedNode(target)
	icmp := make([]byte, 24, 32)
	icmp[0] = icmp6NeighSolicit
	t := target.As16()
	copy(icmp[8:], t[:])
	if !src.IsUnspecified() {
		icmp = append(icmp, 1, 1)
		icmp = append(icmp, from[:]...)
	}
	s, d := src.As16(), dst.As16()
	binary.BigEndian.PutUint16(icmp[2:], icmp6Checksum(s[:], d[:], icmp))
	return ether(mac, from, etherIPv6, ipv6Packet(src, dst, protoICMP6, icmp))
}

// checkAdvert checks f is the advertisement of target at MAC mac, sent to
// the guest with MAC to at address dst, with a checksum gVisor takes.
func checkAdvert(t *testing.T, f []byte, to, mac [6]byte, target, dst netip.Addr) {
	t.Helper()
	if len(f) != 14+ipv6Header+naLen || [6]byte(f[0:6]) != to || [6]byte(f[6:12]) != mac || binary.BigEndian.Uint16(f[12:]) != etherIPv6 {
		t.Fatalf("advert % x", f)
	}
	ip := header.IPv6(f[14:])
	if ip.NextHeader() != protoICMP6 || ip.HopLimit() != 255 || ip.SourceAddress() != tcpip.AddrFrom16(target.As16()) || ip.DestinationAddress() != tcpip.AddrFrom16(dst.As16()) {
		t.Errorf("advert's IPv6 header % x", f[14:54])
	}
	icmp := header.ICMPv6(ip.Payload())
	na := header.NDPNeighborAdvert(icmp.MessageBody())
	if icmp.Type() != header.ICMPv6NeighborAdvert || !na.SolicitedFlag() || !na.OverrideFlag() || na.RouterFlag() || na.TargetAddress() != tcpip.AddrFrom16(target.As16()) {
		t.Errorf("advert % x", icmp)
	}
	it, err := na.Options().Iter(true)
	if err != nil {
		t.Fatal(err)
	}
	opt, done, err := it.Next()
	if err != nil || done {
		t.Fatalf("advert's options: %v %v", done, err)
	}
	if ll, ok := opt.(header.NDPTargetLinkLayerAddressOption); !ok || ll.EthernetAddress() != tcpip.LinkAddress(mac[:]) {
		t.Errorf("advert's option %v", opt)
	}
	c := icmp.Checksum()
	icmp.SetChecksum(0)
	want := header.ICMPv6Checksum(header.ICMPv6ChecksumParams{Header: icmp, Src: ip.SourceAddress(), Dst: ip.DestinationAddress()})
	icmp.SetChecksum(c)
	if c != want {
		t.Errorf("advert's checksum %#04x, want %#04x", c, want)
	}
}

// delivered is the next frame the router gave the guest.
func (tr *testRouter) next(t *testing.T) []byte {
	t.Helper()
	select {
	case f := <-tr.delivered:
		<-tr.offs
		return f
	case <-time.After(5 * time.Second):
		t.Fatalf("nothing delivered; %s", tr.Stats())
		return nil
	}
}

func (tr *testRouter) waitDropped(n uint64) {
	for deadline := time.Now().Add(5 * time.Second); tr.dropped.Load() < n && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
}

func TestRouterNeighbourSolicitation(t *testing.T) {
	for _, noIPv4 := range []bool{false, true} {
		tr := newTestRouter6(t, noIPv4)
		self := tr.Self.MAC
		peerMAC := MAC(peerIP)
		if noIPv4 {
			peerMAC = MAC(peer6)
		}

		// For the gateway: the stack's.
		tr.fromGuest(solicit(self, self6, gw6), virtio.Offload{})
		if l := tr.takeLocal(); len(l) != 1 {
			t.Errorf("noIPv4 %v: %d frames to the stack, want 1", noIPv4, len(l))
		}
		// For a peer, from the guest's address and from its link-local
		// one: answered as the peer would.
		tr.fromGuest(solicit(self, self6, peer6), virtio.Offload{})
		checkAdvert(t, tr.next(t), self, peerMAC, peer6, self6)
		tr.fromGuest(solicit(self, linkLocal(self), peer6), virtio.Offload{})
		checkAdvert(t, tr.next(t), self, peerMAC, peer6, linkLocal(self))
		// For a peer's link-local address, which its MAC makes.
		tr.fromGuest(solicit(self, linkLocal(self), linkLocal(peerMAC)), virtio.Offload{})
		checkAdvert(t, tr.next(t), self, peerMAC, linkLocal(peerMAC), linkLocal(self))
		if tr.answered.Load() != 3 {
			t.Errorf("noIPv4 %v: %d answers", noIPv4, tr.answered.Load())
		}
		// Duplicate address detection, the guest asking for itself, from
		// another MAC: dropped.
		tr.fromGuest(solicit(self, netip.IPv6Unspecified(), self6), virtio.Offload{})
		tr.fromGuest(solicit(self, netip.IPv6Unspecified(), linkLocal(self)), virtio.Offload{})
		tr.fromGuest(solicit(self, self6, self6), virtio.Offload{})
		tr.fromGuest(solicit(peerMAC, peer6, self6), virtio.Offload{})
		if tr.dropped.Load() != 4 || len(tr.delivered) != 0 || len(tr.links.take()) != 0 {
			t.Errorf("noIPv4 %v: dropped %d, delivered %d", noIPv4, tr.dropped.Load(), len(tr.delivered))
		}
		if m, a := tr.dir.counts(); m != 0 || a != 0 {
			t.Errorf("noIPv4 %v: misses %d awaits %d", noIPv4, m, a)
		}
	}
}

// A solicitation for a guest that joined since the directory was read is
// answered once a fresh reading finds it; one for no one is dropped, and
// not looked for again at once.
func TestRouterNeighbourSolicitationLateJoiner(t *testing.T) {
	tr := newTestRouter6(t, false)
	self := tr.Self.MAC
	late := Peer{Container: "late", IP: peer2, IPv6: peer26, MAC: MAC(peer2)}
	tr.dir.mu.Lock()
	tr.dir.later[peer2] = late
	tr.dir.mu.Unlock()
	tr.fromGuest(solicit(self, self6, peer26), virtio.Offload{})
	checkAdvert(t, tr.next(t), self, late.MAC, peer26, self6)

	nobody := netip.MustParseAddr("fd2b:e712:a82f::9")
	tr.fromGuest(solicit(self, self6, nobody), virtio.Offload{})
	tr.waitDropped(1)
	tr.fromGuest(solicit(self, self6, nobody), virtio.Offload{})
	tr.waitDropped(2)
	// A link-local address no peer's MAC makes, by MAC.
	tr.fromGuest(solicit(self, self6, linkLocal(MAC(netip.MustParseAddr("172.18.0.9")))), virtio.Offload{})
	tr.waitDropped(3)
	// Lookups: one for each solicitation; awaits: all but the second for
	// nobody.
	if m, a := tr.dir.counts(); m != 4 || a != 3 || tr.dropped.Load() != 3 {
		t.Errorf("misses %d awaits %d dropped %d", m, a, tr.dropped.Load())
	}
}

// The rest of neighbour discovery, and multicast listener messages, go
// nowhere; other IPv6 multicast goes to every peer; unicast to its peer.
func TestRouterIPv6(t *testing.T) {
	tr := newTestRouter6(t, false)
	self := tr.Self.MAC
	allNodes, allRouters := netip.MustParseAddr("ff02::1"), netip.MustParseAddr("ff02::2")
	icmp := func(typ byte) []byte { return []byte{typ, 0, 0, 0, 0, 0, 0, 0} }
	mld := []byte{protoICMP6, 0, 5, 2, 0, 0, 1, 0} // hop-by-hop: router alert
	mld = append(mld, 143, 0, 0, 0, 0, 0, 0, 0)
	for _, f := range [][]byte{
		ether([6]byte{0x33, 0x33, 0, 0, 0, 2}, self, etherIPv6, ipv6Packet(linkLocal(self), allRouters, protoICMP6, icmp(133))),
		ether([6]byte{0x33, 0x33, 0, 0, 0, 1}, self, etherIPv6, ipv6Packet(self6, allNodes, protoICMP6, append(icmp(136), make([]byte, 16)...))),
		ether([6]byte{0x33, 0x33, 0, 0, 0, 0x16}, self, etherIPv6, ipv6Packet(linkLocal(self), netip.MustParseAddr("ff02::16"), 0, mld)),
		ether([6]byte{0x33, 0x33, 0, 0, 0, 1}, self, etherIPv6, ipv6Packet(self6, allNodes, protoICMP6, icmp(135))), // a runt solicitation
	} {
		tr.fromGuest(f, virtio.Offload{})
	}
	if tr.dropped.Load() != 4 || len(tr.links.take()) != 0 || len(tr.takeLocal()) != 0 {
		t.Errorf("dropped %d", tr.dropped.Load())
	}

	// Multicast that is not theirs: to every peer.
	udp := make([]byte, 8)
	tr.fromGuest(ether([6]byte{0x33, 0x33, 0, 0, 0, 0xfb}, self, etherIPv6, ipv6Packet(self6, netip.MustParseAddr("ff02::fb"), 17, udp)), virtio.Offload{})
	tr.fromGuest(ether([6]byte{0x33, 0x33, 0, 0, 0, 1}, self, etherIPv6, ipv6Packet(self6, allNodes, protoICMP6, icmp(128))), virtio.Offload{})
	if s := tr.links.take(); len(s) != 2 || tr.flooded.Load() != 2 {
		t.Errorf("flooded %d", len(s))
	}
	// Unicast: to the peer's MAC, or the gateway's.
	off := virtio.Offload{NeedsCsum: true, Start: 54, Offset: 16}
	tr.fromGuest(ether(MAC(peerIP), self, etherIPv6, ipv6Packet(self6, peer6, 6, make([]byte, 20))), off)
	if s := tr.links.take(); len(s) != 1 || s[0].to.IPv6 != peer6 || s[0].off != off {
		t.Errorf("to the peer: %+v", s)
	}
	tr.fromGuest(ether(MAC(gwIP), self, etherIPv6, ipv6Packet(self6, netip.MustParseAddr("2001:db8::1"), 6, make([]byte, 20))), virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 1 {
		t.Errorf("%d frames to the gateway", len(l))
	}
	// From a peer: multicast and unicast taken.
	from := Peer{Container: "c-peer", IP: peerIP, IPv6: peer6, MAC: MAC(peerIP)}
	tr.FromPeer(from, ether([6]byte{0x33, 0x33, 0, 0, 0, 0xfb}, from.MAC, etherIPv6, ipv6Packet(peer6, netip.MustParseAddr("ff02::fb"), 17, udp)), virtio.Offload{})
	tr.FromPeer(from, ether(self, from.MAC, etherIPv6, ipv6Packet(peer6, self6, 17, udp)), virtio.Offload{})
	tr.next(t)
	tr.next(t)
}

// On a network without IPv6, IPv6 goes to the stack, which drops it, and
// none comes from peers.
func TestRouterNoIPv6(t *testing.T) {
	tr := newTestRouter(t, peerIP)
	self := tr.Self.MAC
	tr.fromGuest(solicit(self, linkLocal(self), linkLocal(MAC(peerIP))), virtio.Offload{})
	tr.fromGuest(ether(MAC(peerIP), self, etherIPv6, ipv6Packet(linkLocal(self), linkLocal(MAC(peerIP)), 17, make([]byte, 8))), virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 2 || len(tr.links.take()) != 0 {
		t.Errorf("%d frames to the stack, want 2", len(l))
	}
	from := Peer{Container: "c", IP: peerIP, MAC: MAC(peerIP)}
	tr.FromPeer(from, ether(self, from.MAC, etherIPv6, ipv6Packet(linkLocal(from.MAC), linkLocal(self), 17, make([]byte, 8))), virtio.Offload{})
	tr.FromPeer(from, ether([6]byte{0x33, 0x33, 0, 0, 0, 1}, from.MAC, etherIPv6, ipv6Packet(linkLocal(from.MAC), netip.MustParseAddr("ff02::1"), 17, make([]byte, 8))), virtio.Offload{})
	if len(tr.delivered) != 0 || tr.refused.Load() != 2 {
		t.Errorf("delivered %d, refused %d", len(tr.delivered), tr.refused.Load())
	}

	// FromGuestParts hands it straight to the stack.
	var parts [][]byte
	tr.LocalParts = func(p [][]byte) { parts = p }
	f := ether(MAC(peerIP), self, etherIPv6, ipv6Packet(self6, peer6, 17, make([]byte, 8)))
	tr.FromGuestParts([][]byte{f[:10], f[10:]}, virtio.Offload{})
	if len(parts) != 2 {
		t.Errorf("parts %d", len(parts))
	}
}

// An isolated router carries no IPv6 between peers, but still answers
// neighbour solicitations, and passes the gateway's.
func TestRouterIsolatedIPv6(t *testing.T) {
	tr := newTestRouter6(t, false)
	tr.Isolated = true
	self := tr.Self.MAC
	tr.fromGuest(solicit(self, self6, peer6), virtio.Offload{})
	checkAdvert(t, tr.next(t), self, MAC(peerIP), peer6, self6)
	tr.fromGuest(solicit(self, self6, gw6), virtio.Offload{})
	tr.fromGuest(ether(MAC(peerIP), self, etherIPv6, ipv6Packet(self6, peer6, 17, make([]byte, 8))), virtio.Offload{})
	tr.fromGuest(ether([6]byte{0x33, 0x33, 0, 0, 0, 0xfb}, self, etherIPv6, ipv6Packet(self6, netip.MustParseAddr("ff02::fb"), 17, make([]byte, 8))), virtio.Offload{})
	if l := tr.takeLocal(); len(l) != 1 || len(tr.links.take()) != 0 || tr.dropped.Load() != 2 {
		t.Errorf("local %d, dropped %d", len(l), tr.dropped.Load())
	}
	from := Peer{Container: "c-peer", IP: peerIP, IPv6: peer6, MAC: MAC(peerIP)}
	tr.FromPeer(from, ether(self, from.MAC, etherIPv6, ipv6Packet(peer6, self6, 17, make([]byte, 8))), virtio.Offload{})
	if len(tr.delivered) != 0 || tr.refused.Load() != 1 {
		t.Errorf("delivered %d, refused %d", len(tr.delivered), tr.refused.Load())
	}
}

// FromGuestParts routes IPv6 for peers through FromGuest on a network with
// IPv6, and hands the gateway's to LocalParts.
func TestRouterFromGuestPartsIPv6(t *testing.T) {
	tr := newTestRouter6(t, true)
	self := tr.Self.MAC
	var parts [][]byte
	tr.LocalParts = func(p [][]byte) { parts = p }
	f := ether(MAC(peer6), self, etherIPv6, ipv6Packet(self6, peer6, 17, make([]byte, 8)))
	tr.FromGuestParts([][]byte{f[:10], f[10:]}, virtio.Offload{})
	if s := tr.links.take(); len(s) != 1 || s[0].to.IPv6 != peer6 || parts != nil {
		t.Errorf("to the peer: %+v, parts %d", s, len(parts))
	}
	f = ether(MAC(gw6), self, etherIPv6, ipv6Packet(self6, netip.MustParseAddr("2001:db8::1"), 17, make([]byte, 8)))
	tr.FromGuestParts([][]byte{f[:10], f[10:]}, virtio.Offload{})
	if len(parts) != 2 {
		t.Errorf("to the gateway: parts %d", len(parts))
	}
}

func TestPeerFromHello6(t *testing.T) {
	p := Peer{Container: "c", IP: peerIP, IPv6: peer6, MAC: MAC(peerIP)}
	if got, err := PeerFromHello(HelloFrom("n", p, "d")); err != nil || got != p {
		t.Errorf("dual-stack: %+v %v", got, err)
	}
	p = Peer{Container: "c", IPv6: peer6, MAC: MAC(peer6)}
	h := HelloFrom("n", p, "d")
	if h.FromIP != "" || h.FromIP6 != peer6.String() || h.To != "d" || h.Network != "n" {
		t.Errorf("hello %+v", h)
	}
	if got, err := PeerFromHello(h); err != nil || got != p {
		t.Errorf("IPv6 only: %+v %v", got, err)
	}
	for _, h := range []Hello{
		{From: "c"},
		{From: "c", FromIP6: "172.18.0.3"},
		{From: "c", FromIP6: "::ffff:172.18.0.3"},
		{From: "c", FromIP6: "fe80::1%eth0"},
		{From: "c", FromIP: "fd00::3"},
	} {
		if _, err := PeerFromHello(h); err == nil {
			t.Errorf("%+v taken", h)
		}
	}
}
