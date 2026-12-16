package netstack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

// The addresses of a dual-stack network, and of one without IPv4.
var (
	dual6 = Addresses{
		Subnet: netip.MustParsePrefix("172.18.0.0/16"), Gateway: netip.MustParseAddr("172.18.0.1"),
		DNS: netip.MustParseAddr("172.18.0.1"), Guest: netip.MustParseAddr("172.18.0.5"),
		Subnet6: netip.MustParsePrefix("fd2b:e712:a82f::/64"), Gateway6: netip.MustParseAddr("fd2b:e712:a82f::1"),
		Guest6: netip.MustParseAddr("fd2b:e712:a82f::5"), GatewayMAC: [6]byte{2, 0x42, 172, 18, 0, 1},
	}
	only6 = Addresses{
		Subnet6: dual6.Subnet6, Gateway6: dual6.Gateway6, Guest6: dual6.Guest6,
		GatewayMAC: [6]byte{2, 0x42, 0, 0, 0, 1},
	}
)

// A guest connection to an IPv6 address beyond the link goes to the host
// as tcp to [address]:port, from both kinds of network.
func TestIPv6Outbound(t *testing.T) {
	for _, as := range []Addresses{dual6, only6} {
		ln := upperServer(t)
		r := &redirect{target: ln.Addr().String()}
		g := newGuest(t, Config{Dial: r.dial, Addresses: as})
		c, err := g.dialTCP(netip.MustParseAddrPort("[2001:db8::1]:80"), 5*time.Second)
		if err != nil {
			t.Fatalf("%v: %v; %s", as.Guest, err, g.host.Stats())
		}
		c.Write(bytes.Repeat([]byte("ab"), 100<<10))
		c.CloseWrite()
		got, _ := io.ReadAll(c)
		c.Close()
		if !bytes.Equal(got, bytes.Repeat([]byte("AB"), 100<<10)) {
			t.Errorf("got %d bytes back", len(got))
		}
		if calls := r.calls(); len(calls) != 1 || calls[0] != "tcp [2001:db8::1]:80" {
			t.Errorf("dialed %q", calls)
		}
	}
	// IPv4 on a network without it goes nowhere.
	r := &redirect{target: "127.0.0.1:1"}
	g := newGuest(t, Config{Dial: r.dial, Addresses: only6})
	if _, err := g.host.targetAddr(addr(netip.MustParseAddr("93.184.216.34"))); err {
		t.Error("IPv4 target on a network without IPv4")
	}
}

// With HostGateway, the IPv6 gateway reaches the host's loopback.
func TestIPv6HostGateway(t *testing.T) {
	ln := upperServer(t)
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	g := newGuest(t, Config{Addresses: dual6, HostGateway: true})
	c, err := g.dialTCP(netip.AddrPortFrom(dual6.Gateway6, port), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("loopback"))
	c.CloseWrite()
	if got, _ := io.ReadAll(c); string(got) != "LOOPBACK" {
		t.Errorf("got %q", got)
	}
	// Without it, refused.
	g = newGuest(t, Config{Addresses: dual6})
	if _, err := g.dialTCP(netip.AddrPortFrom(dual6.Gateway6, port), 5*time.Second); err == nil {
		t.Error("the IPv6 gateway reached the host without HostGateway")
	}
}

// tableResolver answers from tables, for the family asked.
type tableResolver struct {
	fakeResolver
	addrs map[string][]netip.Addr
	names map[string]string
}

func (f tableResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, a := range f.addrs[host] {
		if network == "ip" || network == "ip4" && a.Is4() || network == "ip6" && a.Is6() {
			out = append(out, a)
		}
	}
	if out == nil {
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	return out, nil
}

func (f tableResolver) LookupAddr(_ context.Context, a string) ([]string, error) {
	if n, ok := f.names[a]; ok {
		return []string{n}, nil
	}
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

// ask asks the DNS server at server, from the guest, over UDP.
func (g *guest) ask(t *testing.T, server netip.Addr, name string, typ dnsmessage.Type) dnsmessage.Message {
	t.Helper()
	to := full(server, 53)
	c, err := gonet.DialUDP(g.stack, nil, &to, protocol(server))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	q := dnsmessage.Message{Header: dnsmessage.Header{ID: 9, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET}}}
	b, _ := q.Pack()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write(b)
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("%s at %s: %v", name, server, err)
	}
	var m dnsmessage.Message
	if err := m.Unpack(buf[:n]); err != nil {
		t.Fatal(err)
	}
	return m
}

// The DNS server answers at the IPv6 gateway too, AAAA questions through
// the resolver with AAAA, and PTR questions for ip6.arpa.
func TestIPv6DNS(t *testing.T) {
	peer6 := netip.MustParseAddr("fd2b:e712:a82f::6")
	r := tableResolver{
		addrs: map[string][]netip.Addr{"peer": {netip.MustParseAddr("172.18.0.6"), peer6}},
		names: map[string]string{peer6.String(): "peer.net."},
	}
	g := newGuest(t, Config{Addresses: dual6, Resolver: r, AAAA: true})
	for _, server := range []netip.Addr{dual6.DNS, dual6.Gateway6} {
		m := g.ask(t, server, "peer.", dnsmessage.TypeAAAA)
		if len(m.Answers) != 1 || netip.AddrFrom16(m.Answers[0].Body.(*dnsmessage.AAAAResource).AAAA) != peer6 {
			t.Errorf("AAAA at %s: %+v", server, m.Answers)
		}
		m = g.ask(t, server, "peer.", dnsmessage.TypeA)
		if len(m.Answers) != 1 || netip.AddrFrom4(m.Answers[0].Body.(*dnsmessage.AResource).A) != netip.MustParseAddr("172.18.0.6") {
			t.Errorf("A at %s: %+v", server, m.Answers)
		}
	}
	m := g.ask(t, dual6.Gateway6, "6.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.f.2.8.a.2.1.7.e.b.2.d.f.ip6.arpa.", dnsmessage.TypePTR)
	if len(m.Answers) != 1 || m.Answers[0].Body.(*dnsmessage.PTRResource).PTR.String() != "peer.net." {
		t.Errorf("PTR: %v %+v", m.RCode, m.Answers)
	}
	// Without AAAA, as on the default network: empty.
	g = newGuest(t, Config{Addresses: dual6, Resolver: r})
	if m := g.ask(t, dual6.DNS, "peer.", dnsmessage.TypeAAAA); m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != 0 {
		t.Errorf("AAAA without AAAA: %v %+v", m.RCode, m.Answers)
	}
	// On a network without IPv4, at the IPv6 gateway alone.
	g = newGuest(t, Config{Addresses: only6, Resolver: r, AAAA: true})
	if m := g.ask(t, only6.Gateway6, "peer.", dnsmessage.TypeAAAA); len(m.Answers) != 1 {
		t.Errorf("AAAA without IPv4: %+v", m.Answers)
	}
}

func TestReverseIPv6(t *testing.T) {
	a, ok := reverseIPv6("B.A.9.8.7.6.5.0.4.0.0.0.3.0.0.0.2.0.0.0.1.0.0.0.0.0.0.0.1.2.3.4.IP6.ARPA")
	if !ok || a != netip.MustParseAddr("4321:0:1:2:3:4:567:89ab") {
		t.Errorf("got %v %v", a, ok)
	}
	for _, s := range []string{
		"1.0.0.127.in-addr.arpa",
		"b.a.9.8.7.6.5.0.4.0.0.0.3.0.0.0.2.0.0.0.1.0.0.0.0.0.0.0.1.2.3.ip6.arpa",
		"b.a.9.8.7.6.5.0.4.0.0.0.3.0.0.0.2.0.0.0.1.0.0.0.0.0.0.0.1.2.3.g.ip6.arpa",
		"ba.9.8.7.6.5.0.4.0.0.0.3.0.0.0.2.0.0.0.1.0.0.0.0.0.0.0.1.2.3.4..ip6.arpa",
	} {
		if a, ok := reverseIPv6(s); ok {
			t.Errorf("%s: %v", s, a)
		}
	}
}

// The gate hides IPv6 addresses while the host has no IPv6 route.
func TestIPv6Gate(t *testing.T) {
	r := tableResolver{addrs: map[string][]netip.Addr{"x": {netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")}}}
	have := false
	g := IPv6Gate(r, func() bool { return have })
	ctx := context.Background()
	if got, err := g.LookupNetIP(ctx, "ip6", "x"); err != nil || len(got) != 0 {
		t.Errorf("ip6 without a route: %v %v", got, err)
	}
	if got, err := g.LookupNetIP(ctx, "ip", "x"); err != nil || len(got) != 1 || !got[0].Is4() {
		t.Errorf("ip without a route: %v %v", got, err)
	}
	if got, err := g.LookupNetIP(ctx, "ip4", "x"); err != nil || len(got) != 1 {
		t.Errorf("ip4: %v %v", got, err)
	}
	have = true
	if got, err := g.LookupNetIP(ctx, "ip6", "x"); err != nil || len(got) != 1 || !got[0].Is6() {
		t.Errorf("ip6 with a route: %v %v", got, err)
	}
	if got, err := g.LookupNetIP(ctx, "ip", "x"); err != nil || len(got) != 2 {
		t.Errorf("ip with a route: %v %v", got, err)
	}
	t.Logf("this host has IPv6 beyond it: %v", HostHasIPv6())
}

// serveGuest answers connections on ln, in the guest, with the client's
// address the guest saw.
func serveGuest(ln *gonet.TCPListener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			c.Write([]byte(c.RemoteAddr().(*net.TCPAddr).IP.String()))
		}()
	}
}

// fetch connects to host and reads what it says.
func fetch(t *testing.T, host string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(c)
	return string(got)
}

// A client of a published port over IPv6 reaches the guest's IPv6 address,
// from the IPv6 gateway, and its IPv4 address when the guest refuses it
// there; a client over IPv4 reaches the IPv4 address; a guest without IPv4
// is reached over IPv6.
func TestIPv6Publish(t *testing.T) {
	if !HasIPv6Loopback() {
		t.Skip("the host has no ::1")
	}
	ports := []Port{{Host: netip.MustParseAddrPort("[::1]:0"), Guest: 8080}, {Host: netip.MustParseAddrPort("127.0.0.1:0"), Guest: 8080}}
	g := newGuest(t, Config{Addresses: dual6, Publish: ports})
	pub := g.host.Published()
	v6, v4 := pub[0].Host.String(), pub[1].Host.String()

	// Listening on IPv4 alone: the IPv6 client through the fallback.
	ln4, err := gonet.ListenTCP(g.stack, full(dual6.Guest, 8080), protocol(dual6.Guest))
	if err != nil {
		t.Fatal(err)
	}
	go serveGuest(ln4)
	if got := fetch(t, v6); got != dual6.Gateway.String() {
		t.Errorf("IPv6 client, IPv4 server: seen from %q", got)
	}
	if got := fetch(t, v4); got != dual6.Gateway.String() {
		t.Errorf("IPv4 client, IPv4 server: seen from %q", got)
	}
	// Listening on IPv6 too: the IPv6 client there.
	ln6, err := gonet.ListenTCP(g.stack, full(dual6.Guest6, 8080), protocol(dual6.Guest6))
	if err != nil {
		t.Fatal(err)
	}
	go serveGuest(ln6)
	if got := fetch(t, v6); got != dual6.Gateway6.String() {
		t.Errorf("IPv6 client, IPv6 server: seen from %q", got)
	}
	if got := fetch(t, v4); got != dual6.Gateway.String() {
		t.Errorf("IPv4 client, both: seen from %q", got)
	}
	ln4.Close()
	ln6.Close()

	// No IPv4: both clients over IPv6.
	g = newGuest(t, Config{Addresses: only6, Publish: ports})
	pub = g.host.Published()
	ln, err := gonet.ListenTCP(g.stack, full(only6.Guest6, 8080), protocol(only6.Guest6))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveGuest(ln)
	for _, p := range pub {
		if got := fetch(t, p.Host.String()); got != only6.Gateway6.String() {
			t.Errorf("%s client, no IPv4: seen from %q", p.Host, got)
		}
	}
}

// A published UDP port's IPv6 client reaches the guest's IPv6 address.
func TestIPv6PublishUDP(t *testing.T) {
	if !HasIPv6Loopback() {
		t.Skip("the host has no ::1")
	}
	g := newGuest(t, Config{Addresses: dual6, Publish: []Port{{Host: netip.MustParseAddrPort("[::1]:0"), Guest: 9999, Proto: "udp"}}})
	bind := full(dual6.Guest6, 9999)
	gc, err := gonet.DialUDP(g.stack, &bind, nil, protocol(dual6.Guest6))
	if err != nil {
		t.Fatal(err)
	}
	defer gc.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := gc.ReadFrom(buf)
			if err != nil {
				return
			}
			gc.WriteTo(append(bytes.ToUpper(buf[:n]), " from "+from.(*net.UDPAddr).IP.String()...), from)
		}
	}()
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(g.host.Published()[0].Host))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := string(ask(t, c, []byte("six"))); got != "SIX from "+dual6.Gateway6.String() {
		t.Errorf("got %q", got)
	}
}

// echoFrame6 is an ICMPv6 echo request from the guest to the gateway's MAC.
func echoFrame6(as Addresses, from, to netip.Addr, hops uint8, ident, seq uint16, data []byte) []byte {
	msg := make([]byte, header.ICMPv6EchoMinimumSize+len(data))
	h := header.ICMPv6(msg)
	h.SetType(header.ICMPv6EchoRequest)
	h.SetIdent(ident)
	h.SetSequence(seq)
	copy(msg[header.ICMPv6EchoMinimumSize:], data)
	src, dst := tcpip.AddrFrom16(from.As16()), tcpip.AddrFrom16(to.As16()) // mapped ones too
	h.SetChecksum(header.ICMPv6Checksum(header.ICMPv6ChecksumParams{Header: h, Src: src, Dst: dst}))
	frame := make([]byte, header.EthernetMinimumSize+header.IPv6MinimumSize+len(msg))
	header.Ethernet(frame).Encode(&header.EthernetFields{
		SrcAddr: tcpip.LinkAddress(GuestMAC[:]), DstAddr: tcpip.LinkAddress(as.GatewayMAC[:]),
		Type: header.IPv6ProtocolNumber,
	})
	header.IPv6(frame[header.EthernetMinimumSize:]).Encode(&header.IPv6Fields{
		PayloadLength: uint16(len(msg)), TransportProtocol: header.ICMPv6ProtocolNumber, HopLimit: hops,
		SrcAddr: src, DstAddr: dst,
	})
	copy(frame[header.EthernetMinimumSize+header.IPv6MinimumSize:], msg)
	return frame
}

// icmp6Tap collects the ICMPv6 echo replies and errors the stack writes to
// the guest.
type icmp6Tap struct{ got chan header.IPv6 }

func newICMP6Tap() *icmp6Tap { return &icmp6Tap{got: make(chan header.IPv6, 16)} }

func (c *icmp6Tap) tap(frame []byte) {
	if len(frame) < header.EthernetMinimumSize || header.Ethernet(frame).Type() != header.IPv6ProtocolNumber {
		return
	}
	ip := header.IPv6(append([]byte(nil), frame[header.EthernetMinimumSize:]...))
	if !ip.IsValid(len(ip)) || ip.TransportProtocol() != header.ICMPv6ProtocolNumber {
		return
	}
	if typ := header.ICMPv6(ip.Payload()).Type(); typ != header.ICMPv6EchoReply && typ != header.ICMPv6TimeExceeded && typ != header.ICMPv6DstUnreachable {
		return // neighbour discovery
	}
	select {
	case c.got <- ip:
	default:
	}
}

func (c *icmp6Tap) next(t *testing.T, wait time.Duration) header.IPv6 {
	t.Helper()
	select {
	case ip := <-c.got:
		return ip
	case <-time.After(wait):
		return nil
	}
}

func checkICMP6(t *testing.T, ip header.IPv6, src, dst netip.Addr, typ header.ICMPv6Type) header.ICMPv6 {
	t.Helper()
	if ip == nil {
		t.Fatalf("no ICMPv6 %d from %s", typ, src)
	}
	if got := netip.AddrFrom16(ip.SourceAddress().As16()); got != src {
		t.Errorf("from %s, want %s", got, src)
	}
	if got := netip.AddrFrom16(ip.DestinationAddress().As16()); got != dst {
		t.Errorf("to %s, want %s", got, dst)
	}
	h := header.ICMPv6(ip.Payload())
	if h.Type() != typ {
		t.Fatalf("ICMPv6 type %d, want %d", h.Type(), typ)
	}
	sum := header.PseudoHeaderChecksum(header.ICMPv6ProtocolNumber, ip.SourceAddress(), ip.DestinationAddress(), uint16(len(h)))
	if checksum.Checksum(h, sum) != 0xffff {
		t.Errorf("ICMPv6 checksum wrong")
	}
	return h
}

// Pings of the IPv6 gateway are the stack's; beyond it, the pinger's, with
// one hop less, answered from the address asked; a hop limit that runs out
// comes back as time exceeded; what the guest may not reach gets nothing.
func TestPingIPv6(t *testing.T) {
	f := &fakePinger{}
	tap := newICMP6Tap()
	g := newGuestWith(t, Config{Addresses: dual6, Ping: f.ping, HostGateway: true}, 0, tap.tap)
	as := dual6

	g.host.Inject(echoFrame6(as, as.Guest6, as.Gateway6, 64, 1, 1, []byte("gw")))
	checkICMP6(t, tap.next(t, 5*time.Second), as.Gateway6, as.Guest6, header.ICMPv6EchoReply)
	if n := len(f.calls()); n != 0 {
		t.Errorf("pinger asked %d times for the gateway", n)
	}

	dst := netip.MustParseAddr("2001:db8::1")
	data := []byte("abcdefghijklmnop")
	g.host.Inject(echoFrame6(as, as.Guest6, dst, 64, 0x77, 2, data))
	ip := tap.next(t, 5*time.Second)
	h := checkICMP6(t, ip, dst, as.Guest6, header.ICMPv6EchoReply)
	if ip.HopLimit() != 56 || h.Ident() != 0x77 || h.Sequence() != 2 || !bytes.Equal(h.Payload(), data) {
		t.Errorf("reply hops %d ident %#x seq %d data %q", ip.HopLimit(), h.Ident(), h.Sequence(), h.Payload())
	}
	if calls := f.calls(); len(calls) != 1 || calls[0].Dst != dst || calls[0].TTL != 63 || !bytes.Equal(calls[0].Data, data) {
		t.Errorf("pinger asked %+v", calls)
	}

	g.host.Inject(echoFrame6(as, as.Guest6, dst, 1, 9, 3, []byte("x")))
	h = checkICMP6(t, tap.next(t, 5*time.Second), as.Gateway6, as.Guest6, header.ICMPv6TimeExceeded)
	quoted := header.IPv6(h[header.ICMPv6MinimumSize:])
	if netip.AddrFrom16(quoted.DestinationAddress().As16()) != dst {
		t.Errorf("quoted %x", []byte(quoted))
	}
	router := netip.MustParseAddr("2001:db8:ffff::1")
	f.reply = func(Echo) (EchoReply, error) { return EchoReply{From: router, TTLExpired: true}, nil }
	g.host.Inject(echoFrame6(as, as.Guest6, dst, 5, 9, 4, []byte("x")))
	checkICMP6(t, tap.next(t, 5*time.Second), router, as.Guest6, header.ICMPv6TimeExceeded)

	// No route: the gateway says so.
	f.reply = func(Echo) (EchoReply, error) { return EchoReply{}, ErrUnreachable }
	g.host.Inject(echoFrame6(as, as.Guest6, dst, 64, 9, 5, []byte("x")))
	h = checkICMP6(t, tap.next(t, 5*time.Second), as.Gateway6, as.Guest6, header.ICMPv6DstUnreachable)
	if h.Code() != header.ICMPv6NetworkUnreachable {
		t.Errorf("unreachable code %d", h.Code())
	}

	f.reply = func(Echo) (EchoReply, error) { return EchoReply{}, errors.New("unexpected") }
	before := len(f.calls())
	for _, s := range []string{"fd2b:e712:a82f::9", "::1", "fe80::1", "ff02::1", "::ffff:192.0.2.1"} {
		g.host.Inject(echoFrame6(as, as.Guest6, netip.MustParseAddr(s), 64, 1, 1, nil))
	}
	if ip := tap.next(t, 300*time.Millisecond); ip != nil {
		t.Errorf("got a reply from %s", ip.SourceAddress())
	}
	if n := len(f.calls()) - before; n != 0 {
		t.Errorf("pinger asked %d times for addresses the guest may not reach: %+v", n, f.calls()[before:])
	}
}

// A UDP datagram over IPv6 that the stack left without a checksum gets
// one, which Linux needs; one with a checksum, and UDP over IPv4, are left
// as they are.
func TestFillUDP6Checksum(t *testing.T) {
	src, dst := tcpip.AddrFrom16([16]byte{0xfd, 0x51, 15: 1}), tcpip.AddrFrom16([16]byte{0xfd, 0x51, 15: 2})
	payload := []byte("an answer, of odd length")
	frame := make([]byte, header.EthernetMinimumSize+header.IPv6MinimumSize+header.UDPMinimumSize+len(payload))
	header.Ethernet(frame).Encode(&header.EthernetFields{Type: header.IPv6ProtocolNumber})
	ip := header.IPv6(frame[header.EthernetMinimumSize:])
	ip.Encode(&header.IPv6Fields{PayloadLength: uint16(header.UDPMinimumSize + len(payload)),
		TransportProtocol: header.UDPProtocolNumber, HopLimit: 64, SrcAddr: src, DstAddr: dst})
	u := header.UDP(ip.Payload())
	u.Encode(&header.UDPFields{SrcPort: 53, DstPort: 40000, Length: uint16(len(u))})
	copy(u.Payload(), payload)

	fillUDP6Checksum(frame)
	sum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, src, dst, uint16(len(u)))
	if u.Checksum() == 0 || checksum.Checksum(u, sum) != 0xffff {
		t.Fatalf("checksum %#x does not check", u.Checksum())
	}
	u.SetChecksum(0x1234)
	if fillUDP6Checksum(frame); u.Checksum() != 0x1234 {
		t.Errorf("a checksum given was changed to %#x", u.Checksum())
	}
	u.SetChecksum(0)
	header.Ethernet(frame).Encode(&header.EthernetFields{Type: header.IPv4ProtocolNumber})
	if fillUDP6Checksum(frame); u.Checksum() != 0 {
		t.Errorf("an IPv4 frame was changed")
	}
}
