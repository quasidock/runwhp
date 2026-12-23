// Package netstack gives a guest a network without touching the host's
// network configuration. A user-mode TCP/IP stack, gVisor's, sits at the far
// end of the guest's Ethernet link. It terminates the guest's TCP connections
// and UDP flows and carries them on over ordinary host sockets, answers DNS
// through the host's resolver, and publishes guest ports as host listeners.
//
// Nothing here depends on the hypervisor: frames from the guest come in
// through Inject and frames for it leave through Config.Output, so tests
// connect a second stack in the guest's place.
package netstack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	gvlog "gvisor.dev/gvisor/pkg/log"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/quasidock/runwhp/internal/nettrace"
	"github.com/quasidock/runwhp/internal/virtio"
)

// The default network's addresses, after QEMU's user-mode networking. The
// guest is the only machine on it; the stack answers at both the gateway
// and the DNS address. Gateway is also where every guest reaches the host,
// whatever network it is on: host-gateway names it.
var (
	Subnet  = netip.MustParsePrefix("10.0.2.0/24")
	Gateway = netip.MustParseAddr("10.0.2.2")
	DNS     = netip.MustParseAddr("10.0.2.3")
	Guest   = netip.MustParseAddr("10.0.2.15")

	GatewayMAC = [6]byte{0x02, 0, 0, 0, 0, 0x02}
	GuestMAC   = [6]byte{0x02, 0, 0, 0, 0, 0x0f}
)

// Addresses are the addresses on a guest's link: its subnet, the guest's
// own address, and the gateway and DNS server, which the stack answers at;
// and on an IPv6 link, its IPv6 subnet, the guest's IPv6 address and the
// gateway's, which answers DNS too. A link without IPv4 has only those.
type Addresses struct {
	Subnet              netip.Prefix
	Gateway, DNS, Guest netip.Addr
	Subnet6             netip.Prefix
	Gateway6, Guest6    netip.Addr
	GatewayMAC          [6]byte
}

// has4 and has6 say whether the link has IPv4 and IPv6.
func (a Addresses) has4() bool { return a.Gateway.IsValid() }
func (a Addresses) has6() bool { return a.Gateway6.IsValid() }

// guests are the guest's addresses to reach it at, best first, for a
// client of a published port over IPv6 or not: its IPv6 address before
// its IPv4 one for the first, as Docker's proxy reaches a container on
// the family its client came on; the IPv4 one alone for the second, but
// for a guest without, as before there was IPv6.
func (a Addresses) guests(v6 bool) []netip.Addr {
	switch {
	case !a.Guest.IsValid():
		return []netip.Addr{a.Guest6}
	case v6 && a.Guest6.IsValid():
		return []netip.Addr{a.Guest6, a.Guest}
	}
	return []netip.Addr{a.Guest}
}

// Default is the default network's addresses.
var Default = Addresses{Subnet: Subnet, Gateway: Gateway, DNS: DNS, Guest: Guest, GatewayMAC: GatewayMAC}

// MTU is the link's MTU. The link never reaches a wire, so it is as large as
// IPv4 allows (less room for headers, as slirp4netns uses): fewer, larger
// frames mean fewer VM exits per byte.
const MTU = 65520

const (
	nicID        = 1
	inboundQueue = 512
	dialTimeout  = 30 * time.Second
	udpIdle      = 60 * time.Second
	tcpInFlight  = 256

	// hostSocketBuffer is each host TCP socket's send and receive buffer.
	// Windows's defaults held a transfer through the loopback to well under
	// 1 GB/s, unevenly, as each write waited for the last to drain.
	hostSocketBuffer = 4 << 20
	// copyBuffer is what one read and one write move between a guest's
	// connection and the host's.
	copyBuffer = 256 << 10
	// receiveBufferMax is the most a guest connection's receive window
	// grows to, as the stack tunes it to what the host side reads; it
	// starts at gVisor's default, 1 MiB, which held a guest sending at 1 GB/s
	// to the window most of the time.
	receiveBufferMax = 16 << 20
)

// timeWait is how long a connection the stack closed first keeps its
// addresses and ports, against a segment of it coming late: gVisor's 60 s
// is for a network, but the guest's frames come in order. A guest picks a
// port again once its own side has closed, and gVisor gives a SYN for a
// connection in TIME-WAIT to a listener only, which the forwarder is not:
// it held the SYN, and answered it with a reset as the TIME-WAIT ended.
// reuseTimeWait ends such a connection before its SYN reaches it, as Linux
// reuses one in TIME-WAIT for a new SYN. A variable for tests.
var timeWait = 200 * time.Millisecond

// Port is a guest port published on the host. A Host port of 0 asks for
// any port the system has free, as Docker's random host ports do.
type Port struct {
	Host  netip.AddrPort
	Guest uint16
	// Proto is "udp" for a UDP port, and empty for TCP, so that records of
	// TCP ports read the same as before there were others.
	Proto string `json:",omitempty"`
	// Unaddressed ports were published without an address: Host's is one
	// of those such ports listen on, which the port was given for each.
	Unaddressed bool `json:",omitempty"`
}

// Random reports whether the port asks for any free host port.
func (p Port) Random() bool { return p.Host.Port() == 0 }

// Protocol is the port's protocol: "tcp" or "udp".
func (p Port) Protocol() string {
	if p.Proto == "" {
		return "tcp"
	}
	return p.Proto
}

func (p Port) String() string { return fmt.Sprintf("%s->%d/%s", p.Host, p.Guest, p.Protocol()) }

// ParseProto reads a port's protocol as Docker writes it, into Port.Proto:
// "" or "tcp" is TCP, "udp" UDP; nothing else can be published.
func ParseProto(s string) (string, error) {
	switch strings.ToLower(s) {
	case "", "tcp":
		return "", nil
	case "udp":
		return "udp", nil
	}
	return "", fmt.Errorf("%s ports cannot be published: runwhp publishes TCP and UDP ports", s)
}

// Config configures a Stack.
type Config struct {
	// Output receives each Ethernet frame for the guest, which it may keep.
	// It is called from one goroutine at a time and must not block.
	Output func(frame []byte)
	// Addresses are the link's; the zero value means Default.
	Addresses Addresses
	// Refuse lists further subnets the guest may not reach through the
	// stack: other guests' networks, which the stack must not carry to the
	// host.
	Refuse []netip.Prefix
	// HostGateway makes connections to the gateway address, or the default
	// network's, reach the host's loopback: 127.0.0.1, or ::1 for a port
	// only ::1 or :: listens on. Without it the gateway refuses them.
	HostGateway bool
	// Internal stacks carry nothing beyond their gateway: an internal
	// network's, whose containers reach only each other, as Docker's do.
	Internal bool
	// MTU is the link's; 0 means MTU.
	MTU int
	// Publish lists guest ports to listen for on the host.
	Publish []Port
	// Dial opens host connections; nil means a net.Dialer. Tests replace it.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Resolver answers DNS queries; nil means net.DefaultResolver, which on
	// Windows asks the system resolver.
	Resolver Resolver
	// AAAA has AAAA questions go to Resolver; without it they get an empty
	// answer, which sends clients straight to IPv4, as on the default
	// network, where IPv6 goes nowhere.
	AAAA bool
	// Ping sends the guest's echo requests for addresses beyond the link
	// from the host; nil means the system's, where there is one. Without
	// one, only the stack's own addresses answer pings.
	Ping Pinger
	// GuestChecksums, if set, reports whether the guest takes frames
	// without TCP and UDP checksums, which the stack then leaves out.
	GuestChecksums func() bool
	// Logf receives diagnostics. nil discards them.
	Logf func(format string, a ...any)
}

// Stack is the host end of a guest's network link.
type Stack struct {
	cfg    Config
	stack  *stack.Stack
	link   *channel.Endpoint
	in     chan []byte
	ctx    context.Context
	cancel context.CancelFunc
	loops  sync.WaitGroup

	// The DNS server's sockets: at the IPv4 DNS address, and the IPv6
	// gateway, as the link has them.
	dnsUDP []*gonet.UDPConn
	dnsTCP []*gonet.TCPListener
	// pub serves cfg.Publish's ports, through this stack alone; nil for
	// none.
	pub *Publisher
	// udpIn are the flows of published UDP ports' clients carried
	// through this stack, whichever publisher's.
	udpIn udpFlows

	mu      sync.Mutex
	closed  bool
	closers map[io.Closer]struct{} // live connections, closed by Close

	pings chan struct{} // a token for each ping in flight

	tcpFlows, udpFlows, publishedConns, dnsQueries atomic.Uint64
	refused, dialFailures, inDropped               atomic.Uint64
	timeWaitReused                                 atomic.Uint64

	// aborted holds the connections in TIME-WAIT reuseTimeWait ended,
	// until the reset each sends as it ends is dropped; naborted counts
	// them. See dropAbortReset.
	abortMu                  sync.Mutex
	aborted                  map[stack.TransportEndpointID]time.Time
	naborted                 atomic.Int32
	pingsSent, pingsDropped  atomic.Uint64
	udpFlowsIn, udpInDropped atomic.Uint64

	// For RUNWHP_TRACE=net: frames each way, the inbound queue's most, and
	// the time the inbound and outbound goroutines spent on frames.
	inFrames, outFrames, outBytes atomic.Uint64
	inHigh, inNanos, outNanos     atomic.Int64
}

// publishedSocket is a published port's host socket: a TCP listener or a
// UDP socket.
type publishedSocket struct {
	ln net.Listener
	pc *net.UDPConn
}

func (p publishedSocket) close() {
	if p.ln != nil {
		p.ln.Close()
	}
	if p.pc != nil {
		p.pc.Close()
	}
}

// New builds the stack, opens the published ports' listeners, and starts
// serving. A port that cannot be published fails New.
func New(cfg Config) (*Stack, error) {
	if cfg.Output == nil {
		return nil, errors.New("netstack: Config.Output is nil")
	}
	if cfg.Dial == nil {
		cfg.Dial = (&net.Dialer{}).DialContext
	}
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.Ping == nil {
		cfg.Ping = systemPinger()
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if !cfg.Addresses.Guest.IsValid() && !cfg.Addresses.Guest6.IsValid() {
		cfg.Addresses = Default
	}
	// gVisor logs to stderr by default, which in runwhp is the container's
	// stderr. Its logger is global; the latest stack's Logf gets it.
	gvlog.SetTarget(logEmitter(cfg.Logf))
	s := &Stack{cfg: cfg, in: make(chan []byte, inboundQueue), closers: map[io.Closer]struct{}{},
		pings: make(chan struct{}, pingsInFlight)}

	// Listeners first, so a busy port fails before anything else starts.
	if len(cfg.Publish) > 0 {
		var err error
		if s.pub, err = Publish(cfg.Publish, cfg.Logf); err != nil {
			return nil, err
		}
	}

	protos := []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol}
	transports := []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4}
	if cfg.Addresses.has6() {
		// The gateway's address is the guest's router by its route, not
		// by advertisement: no router solicitations or advertisements, no
		// duplicate address detection, no addresses of its own making.
		protos = append(protos, ipv6.NewProtocolWithOptions(ipv6.Options{
			NDPConfigs: ipv6.NDPConfigurations{HandleRAs: ipv6.HandlingRAsDisabled},
		}))
		transports = append(transports, icmp.NewProtocol6)
	}
	s.stack = stack.New(stack.Options{NetworkProtocols: protos, TransportProtocols: transports})
	mtu := cfg.MTU
	if mtu <= 0 || mtu > MTU {
		mtu = MTU
	}
	s.link = channel.New(inboundQueue, uint32(mtu+header.EthernetMinimumSize), tcpip.LinkAddress(cfg.Addresses.GatewayMAC[:]))
	if err := s.setup(); err != nil {
		s.pub.Close()
		s.stack.Destroy()
		return nil, err
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())

	s.loops.Add(2 + len(s.dnsUDP) + len(s.dnsTCP))
	go s.inbound()
	go s.outbound()
	for _, c := range s.dnsUDP {
		go s.serveDNSUDP(c)
	}
	for _, ln := range s.dnsTCP {
		go s.serveDNSTCP(ln)
	}
	if s.pub != nil {
		s.pub.SetTarget(s)
	}
	return s, nil
}

func (s *Stack) setup() error {
	st := s.stack
	if err := st.CreateNIC(nicID, ethernet.New(&link{s.link, s.cfg.GuestChecksums})); err != nil {
		return fmt.Errorf("netstack: creating the NIC: %s", err)
	}
	// Promiscuous: take packets for any address, since every destination
	// the guest reaches is behind this stack. Spoofing: answer from those
	// addresses.
	if err := st.SetPromiscuousMode(nicID, true); err != nil {
		return fmt.Errorf("netstack: %s", err)
	}
	if err := st.SetSpoofing(nicID, true); err != nil {
		return fmt.Errorf("netstack: %s", err)
	}
	as := s.cfg.Addresses
	var own []tcpip.ProtocolAddress
	var routes []tcpip.Route
	if as.has4() {
		for i, a := range []netip.Addr{as.Gateway, as.DNS} {
			if i == 1 && a == as.Gateway {
				break // DNS at the gateway
			}
			own = append(own, tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber,
				AddressWithPrefix: tcpip.AddressWithPrefix{Address: addr(a), PrefixLen: as.Subnet.Bits()}})
		}
		routes = append(routes, tcpip.Route{Destination: header.IPv4EmptySubnet, NIC: nicID})
	}
	if as.has6() {
		own = append(own, tcpip.ProtocolAddress{Protocol: ipv6.ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{Address: addr(as.Gateway6), PrefixLen: as.Subnet6.Bits()}})
		routes = append(routes, tcpip.Route{Destination: header.IPv6EmptySubnet, NIC: nicID})
	}
	for _, pa := range own {
		if err := st.AddProtocolAddress(nicID, pa, stack.AddressProperties{}); err != nil {
			return fmt.Errorf("netstack: adding %s: %s", pa.AddressWithPrefix.Address, err)
		}
	}
	st.SetRouteTable(routes)
	sack := tcpip.TCPSACKEnabled(true)
	st.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	var rcv tcpip.TCPReceiveBufferSizeRangeOption
	if err := st.TransportProtocolOption(tcp.ProtocolNumber, &rcv); err != nil {
		return fmt.Errorf("netstack: %s", err)
	}
	rcv.Max = max(rcv.Max, receiveBufferMax)
	if err := st.SetTransportProtocolOption(tcp.ProtocolNumber, &rcv); err != nil {
		return fmt.Errorf("netstack: %s", err)
	}
	moderate := tcpip.TCPModerateReceiveBufferOption(true)
	if err := st.SetTransportProtocolOption(tcp.ProtocolNumber, &moderate); err != nil {
		return fmt.Errorf("netstack: %s", err)
	}
	tw := tcpip.TCPTimeWaitTimeoutOption(timeWait)
	if err := st.SetTransportProtocolOption(tcp.ProtocolNumber, &tw); err != nil {
		return fmt.Errorf("netstack: %s", err)
	}

	st.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(st, 0, tcpInFlight, s.forwardTCP).HandlePacket)
	st.SetTransportProtocolHandler(udp.ProtocolNumber, udp.NewForwarder(st, s.forwardUDP).HandlePacket)
	// The ICMP transports have to be registered for their handlers to run.
	st.SetTransportProtocolHandler(icmp.ProtocolNumber4, s.forwardICMP)
	if as.has6() {
		st.SetTransportProtocolHandler(icmp.ProtocolNumber6, s.forwardICMP6)
	}

	var servers []netip.Addr
	if as.has4() {
		servers = append(servers, as.DNS)
	}
	if as.has6() {
		servers = append(servers, as.Gateway6)
	}
	for _, a := range servers {
		dns := tcpip.FullAddress{NIC: nicID, Addr: addr(a), Port: 53}
		c, err := gonet.DialUDP(st, &dns, nil, protocol(a))
		if err != nil {
			s.closeDNS()
			return fmt.Errorf("netstack: DNS over UDP at %s: %w", a, err)
		}
		s.dnsUDP = append(s.dnsUDP, c)
		ln, err := gonet.ListenTCP(st, dns, protocol(a))
		if err != nil {
			s.closeDNS()
			return fmt.Errorf("netstack: DNS over TCP at %s: %w", a, err)
		}
		s.dnsTCP = append(s.dnsTCP, ln)
	}
	return nil
}

// closeDNS closes the DNS server's sockets.
func (s *Stack) closeDNS() {
	for _, c := range s.dnsUDP {
		c.Close()
	}
	for _, ln := range s.dnsTCP {
		ln.Close()
	}
}

// addr is a in gVisor's terms, IPv4 or IPv6; nothing for no address.
func addr(a netip.Addr) tcpip.Address {
	switch a = a.Unmap(); {
	case a.Is4():
		return tcpip.AddrFrom4(a.As4())
	case a.Is6():
		return tcpip.AddrFrom16(a.As16())
	}
	return tcpip.Address{}
}

// fromAddr is gVisor's address a as a netip.Addr.
func fromAddr(a tcpip.Address) netip.Addr {
	switch a.Len() {
	case 4:
		return netip.AddrFrom4(a.As4())
	case 16:
		return netip.AddrFrom16(a.As16())
	}
	return netip.Addr{}
}

// protocol is the network protocol of address a.
func protocol(a netip.Addr) tcpip.NetworkProtocolNumber {
	if a.Unmap().Is4() {
		return ipv4.ProtocolNumber
	}
	return ipv6.ProtocolNumber
}

// link is the NIC's end of the guest's link, whose checksum offloads follow
// the guest's driver.
type link struct {
	*channel.Endpoint
	guestChecksums func() bool
}

// Capabilities tells the stack not to check the checksums of frames from
// the guest: the guest is the only sender on the link, every frame ends in
// this stack, and a guest that may leave checksums partial does. Nor does
// the stack compute them for a guest that takes frames without them. The
// stack asks for every packet, so this follows the driver as it changes.
func (l *link) Capabilities() stack.LinkEndpointCapabilities {
	c := l.Endpoint.Capabilities() | stack.CapabilityRXChecksumOffload
	if l.guestChecksums != nil && l.guestChecksums() {
		c |= stack.CapabilityTXChecksumOffload
	}
	return c
}

// logEmitter passes gVisor's log messages to a Logf.
type logEmitter func(format string, a ...any)

func (f logEmitter) Emit(_ int, _ gvlog.Level, _ time.Time, format string, a ...any) {
	f("gvisor: "+format, a...)
}

// reuseTimeWait ends the stack's connection in TIME-WAIT that frame, from
// the guest, would start again, if it is a SYN and there is one, so that
// the SYN reaches the forwarder rather than waiting on the connection.
// Abort takes the connection out of the stack before it returns. It also
// sends the guest a reset, which outbound drops: Linux in SYN-SENT ignores
// a reset that acknowledges nothing it sent, but then sends its SYN again
// a few milliseconds on, as the forwarder may not have answered yet.
func (s *Stack) reuseTimeWait(frame []byte) {
	proto, src, dst, seg, ok := tcpSegment(frame)
	if !ok || seg.Flags()&(header.TCPFlagSyn|header.TCPFlagAck) != header.TCPFlagSyn {
		return
	}
	id := stack.TransportEndpointID{
		LocalPort:     seg.DestinationPort(),
		LocalAddress:  dst,
		RemotePort:    seg.SourcePort(),
		RemoteAddress: src,
	}
	ep, ok := s.stack.FindTransportEndpoint(proto, tcp.ProtocolNumber, id, nicID).(*tcp.Endpoint)
	if ok && ep.EndpointState() == tcp.StateTimeWait {
		s.abortMu.Lock()
		if s.aborted == nil {
			s.aborted = map[stack.TransportEndpointID]time.Time{}
		}
		if _, ok := s.aborted[id]; !ok {
			s.naborted.Add(1)
		}
		s.aborted[id] = time.Now()
		s.abortMu.Unlock()
		ep.Abort()
		s.timeWaitReused.Add(1)
	}
}

// dropAbortReset reports whether frame, for the guest, is the reset of a
// connection reuseTimeWait ended, which is not sent; it forgets one whose
// reset has not come in a few seconds.
func (s *Stack) dropAbortReset(frame []byte) bool {
	_, src, dst, seg, ok := tcpSegment(frame)
	if !ok || seg.Flags()&header.TCPFlagRst == 0 {
		return false
	}
	id := stack.TransportEndpointID{
		LocalPort:     seg.SourcePort(),
		LocalAddress:  src,
		RemotePort:    seg.DestinationPort(),
		RemoteAddress: dst,
	}
	s.abortMu.Lock()
	defer s.abortMu.Unlock()
	_, drop := s.aborted[id]
	for k, at := range s.aborted {
		if k == id || time.Since(at) > 5*time.Second {
			delete(s.aborted, k)
			s.naborted.Add(-1)
		}
	}
	return drop
}

// tcpSegment is the TCP segment in Ethernet frame, IPv4 or IPv6, if it
// holds one whole: its network protocol, addresses and segment. An IPv6
// packet with extension headers is not taken apart.
func tcpSegment(frame []byte) (tcpip.NetworkProtocolNumber, tcpip.Address, tcpip.Address, header.TCP, bool) {
	if len(frame) < header.EthernetMinimumSize {
		return 0, tcpip.Address{}, tcpip.Address{}, nil, false
	}
	var src, dst tcpip.Address
	var payload []byte
	proto := header.Ethernet(frame).Type()
	switch b := frame[header.EthernetMinimumSize:]; proto {
	case header.IPv4ProtocolNumber:
		ip := header.IPv4(b)
		if len(b) < header.IPv4MinimumSize || !ip.IsValid(len(ip)) || ip.TransportProtocol() != header.TCPProtocolNumber || ip.More() || ip.FragmentOffset() != 0 {
			return 0, src, dst, nil, false
		}
		src, dst, payload = ip.SourceAddress(), ip.DestinationAddress(), ip.Payload()
	case header.IPv6ProtocolNumber:
		ip := header.IPv6(b)
		if !ip.IsValid(len(ip)) || ip.TransportProtocol() != header.TCPProtocolNumber {
			return 0, src, dst, nil, false
		}
		src, dst, payload = ip.SourceAddress(), ip.DestinationAddress(), ip.Payload()
	default:
		return 0, src, dst, nil, false
	}
	seg := header.TCP(payload)
	if len(seg) < header.TCPMinimumSize {
		return 0, src, dst, nil, false
	}
	return proto, src, dst, seg, true
}

// fillUDP6Checksum computes the checksum of a UDP datagram over IPv6 that
// the stack left without one, as it does with the guest's checksums
// offloaded: the frame goes to the guest marked as checked, which serves
// TCP, and UDP over IPv4, whose zero checksum means none; but IPv6 makes
// UDP's checksum mandatory, and Linux drops a datagram whose checksum is
// zero however it is marked.
func fillUDP6Checksum(frame []byte) {
	if len(frame) < header.EthernetMinimumSize+header.IPv6MinimumSize+header.UDPMinimumSize ||
		header.Ethernet(frame).Type() != header.IPv6ProtocolNumber {
		return
	}
	ip := header.IPv6(frame[header.EthernetMinimumSize:])
	if !ip.IsValid(len(ip)) || ip.NextHeader() != uint8(header.UDPProtocolNumber) {
		return
	}
	u := header.UDP(ip.Payload())
	if len(u) < header.UDPMinimumSize || u.Checksum() != 0 || int(u.Length()) != len(u) {
		return
	}
	sum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, ip.SourceAddress(), ip.DestinationAddress(), uint16(len(u)))
	c := ^checksum.Checksum(u, sum)
	if c == 0 {
		c = 0xffff
	}
	u.SetChecksum(c)
}

// Inject hands the stack a frame from the guest, which the stack keeps. It
// never blocks: when the stack is behind, the frame is dropped, as a full NIC
// queue would drop it.
func (s *Stack) Inject(frame []byte) {
	select {
	case s.in <- frame:
		if nettrace.On {
			nettrace.Max(&s.inHigh, int64(len(s.in)))
		}
	default:
		s.inDropped.Add(1)
	}
}

// InjectParts is Inject for a frame in parts, which it copies into a buffer
// of the stack's own and hands to the stack at once, on the caller's
// goroutine: the frame costs one copy, and no wait for the stack's own
// goroutine. The caller may reuse the parts when it returns. It must not
// be mixed with Inject for frames whose order matters.
func (s *Stack) InjectParts(parts [][]byte) {
	var start time.Time
	if nettrace.On {
		start = time.Now()
	}
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	if size > buffer.MaxChunkSize || s.ctx.Err() != nil {
		s.inDropped.Add(1)
		return
	}
	v := buffer.NewViewSize(size)
	b := v.AsSlice()
	n := 0
	for _, p := range parts {
		n += copy(b[n:], p)
	}
	if announcesAddress(b) {
		return
	}
	s.reuseTimeWait(b)
	pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithView(v)})
	s.link.InjectInbound(0, pkt) // the Ethernet layer reads the type
	pkt.DecRef()
	if nettrace.On {
		s.inFrames.Add(1)
		s.inNanos.Add(int64(time.Since(start)))
	}
}

// announcesAddress reports whether an Ethernet frame is an ARP request for
// the sender's own address, as FreeBSD sends one for each it takes: the
// stack, which answers for every address, would say it has it.
func announcesAddress(frame []byte) bool {
	const eth, arpLen = header.EthernetMinimumSize, header.ARPSize
	if len(frame) < eth+arpLen || frame[12] != 0x08 || frame[13] != 0x06 {
		return false
	}
	a := header.ARP(frame[eth:])
	return a.IsValid() && bytes.Equal(a.ProtocolAddressSender(), a.ProtocolAddressTarget())
}

// Close stops publishing, closes every connection, and stops the stack.
func (s *Stack) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	closers := s.closers
	s.closers = nil
	s.mu.Unlock()

	s.cancel()
	s.pub.Close()
	for c := range closers {
		c.Close()
	}
	s.closeDNS()
	s.stack.Close()
	s.link.Close()
	s.loops.Wait()
	// The stack's own workers stop promptly once it is closed; do not let a
	// straggler hold up the exit.
	done := make(chan struct{})
	go func() {
		s.stack.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

// Published returns the ports the stack listens on, as they were bound:
// one asked for as port 0 has the port the system chose.
func (s *Stack) Published() []Port {
	if s.pub == nil {
		return []Port{}
	}
	return s.pub.Ports()
}

// TraceStats summarises the stack's frames for RUNWHP_TRACE=net.
func (s *Stack) TraceStats() string {
	return fmt.Sprintf("stack in %d frames %.1f ms, queue high %d, %d dropped; out %d frames %d MiB %.1f ms",
		s.inFrames.Load(), float64(s.inNanos.Load())/1e6, s.inHigh.Load(), s.inDropped.Load(),
		s.outFrames.Load(), s.outBytes.Load()>>20, float64(s.outNanos.Load())/1e6)
}

// Stats summarises the stack's activity.
func (s *Stack) Stats() string {
	return fmt.Sprintf("network: %d tcp and %d udp flows out, %d connections and %d udp flows in (%d dropped), %d dns queries, %d pings out (%d dropped), %d refused, %d dial failures, %d frames dropped, %d connections in TIME-WAIT reused",
		s.tcpFlows.Load(), s.udpFlows.Load(), s.publishedConns.Load(), s.udpFlowsIn.Load(), s.udpInDropped.Load(), s.dnsQueries.Load(),
		s.pingsSent.Load(), s.pingsDropped.Load(),
		s.refused.Load(), s.dialFailures.Load(), s.inDropped.Load(), s.timeWaitReused.Load())
}

func (s *Stack) inbound() {
	defer s.loops.Done()
	for {
		select {
		case frame := <-s.in:
			var start time.Time
			if nettrace.On {
				start = time.Now()
			}
			if announcesAddress(frame) {
				continue
			}
			s.reuseTimeWait(frame)
			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
			s.link.InjectInbound(0, pkt) // the Ethernet layer reads the type
			pkt.DecRef()
			if nettrace.On {
				s.inFrames.Add(1)
				s.inNanos.Add(int64(time.Since(start)))
			}
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Stack) outbound() {
	defer s.loops.Done()
	for {
		pkt := s.link.ReadContext(s.ctx)
		if pkt == nil {
			return
		}
		var start time.Time
		if nettrace.On {
			start = time.Now()
		}
		// Output takes the frame for itself; the device gives a large one
		// back to the pool once copied into the guest.
		frame := virtio.GetFrame(pkt.Size())[:0]
		for _, b := range pkt.AsSlices() {
			frame = append(frame, b...)
		}
		pkt.DecRef()
		if s.naborted.Load() > 0 && s.dropAbortReset(frame) {
			virtio.PutFrame(frame)
			continue
		}
		fillUDP6Checksum(frame)
		s.cfg.Output(frame)
		if nettrace.On {
			s.outFrames.Add(1)
			s.outBytes.Add(uint64(len(frame)))
			s.outNanos.Add(int64(time.Since(start)))
		}
	}
}

// target maps the destination of a guest flow to the host address it is
// carried to. ok is false when the guest may not reach it: the gateway
// without HostGateway, the rest of its own subnets, the default network's
// and those Refuse lists, addresses that would otherwise end up on the
// host's loopback or broadcast, and for IPv6 link-local, multicast and
// IPv4-mapped addresses, and anything on a link without IPv6. Root in the guest can address packets to
// 127.0.0.1, so loopback is refused here rather than trusted to the guest's
// routing. A flow to the gateway goes to whichever of the host's loopback
// addresses listens on its port, for udp or TCP.
func (s *Stack) target(a tcpip.Address, port uint16, udp bool) (netip.AddrPort, bool) {
	if port == 0 {
		return netip.AddrPort{}, false
	}
	ip, ok := s.targetAddr(a)
	if !ok {
		return netip.AddrPort{}, false
	}
	if ip.IsLoopback() {
		// Only the gateway maps to the loopback: targetAddr refuses it
		// otherwise.
		ip = loopbackFor(udp, port)
	}
	return netip.AddrPortFrom(ip, port), true
}

// loopbackFor is hostLoopback; tests replace it.
var loopbackFor = hostLoopback

// targetAddr is target for the address alone, as for a ping.
func (s *Stack) targetAddr(a tcpip.Address) (netip.Addr, bool) {
	as := s.cfg.Addresses
	if s.cfg.Internal {
		return netip.Addr{}, false
	}
	ip := fromAddr(a)
	switch {
	case ip.Is4() && as.has6() && !as.has4(), ip.Is6() && !as.has6():
		return netip.Addr{}, false
	case ip.Is4() && (ip == as.Gateway || ip == Gateway), ip.Is6() && ip == as.Gateway6:
		if !s.cfg.HostGateway {
			return netip.Addr{}, false
		}
		ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	case ip.Is4() && (as.Subnet.Contains(ip) || Subnet.Contains(ip) || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255})),
		ip.Is6() && (as.Subnet6.Contains(ip) || ip.IsLinkLocalUnicast() || ip.Is4In6()),
		!ip.IsValid(), ip.IsLoopback(), ip.IsUnspecified(), ip.IsMulticast():
		return netip.Addr{}, false
	}
	for _, p := range s.cfg.Refuse {
		if p.Contains(ip) {
			return netip.Addr{}, false
		}
	}
	return ip, true
}

// forwardTCP carries a guest connection to the host. It dials first, so a
// refusal on the host reaches the guest as a reset rather than as a
// connection that opens and closes at once. It runs on a goroutine of its
// own.
func (s *Stack) forwardTCP(r *tcp.ForwarderRequest) {
	id := r.ID()
	dst, ok := s.target(id.LocalAddress, id.LocalPort, false)
	if !ok {
		s.refused.Add(1)
		r.Complete(true)
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, dialTimeout)
	host, err := s.cfg.Dial(ctx, "tcp", dst.String())
	cancel()
	if err != nil {
		s.dialFailures.Add(1)
		s.cfg.Logf("tcp to %s: %v", dst, err)
		r.Complete(true)
		return
	}
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		host.Close()
		r.Complete(true)
		return
	}
	r.Complete(false)
	s.tcpFlows.Add(1)
	s.splice(gonet.NewTCPConn(&wq, ep), host)
}

// forwardUDP carries a guest UDP flow to the host. It runs on the stack's
// inbound path, so the flow's work happens on goroutines of its own.
// Returning false makes the stack answer with port unreachable.
func (s *Stack) forwardUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	dst, ok := s.target(id.LocalAddress, id.LocalPort, true)
	if !ok {
		s.refused.Add(1)
		return false
	}
	var wq waiter.Queue
	ep, err := r.CreateEndpoint(&wq)
	if err != nil {
		s.cfg.Logf("udp to %s: %s", dst, err)
		return true
	}
	s.udpFlows.Add(1)
	go s.relayUDP(gonet.NewUDPConn(&wq, ep), dst)
	return true
}

// relayUDP passes datagrams both ways between a guest flow and a connected
// host socket until neither side has sent anything for udpIdle.
func (s *Stack) relayUDP(guest *gonet.UDPConn, dst netip.AddrPort) {
	host, err := s.cfg.Dial(s.ctx, "udp", dst.String())
	if err != nil {
		s.dialFailures.Add(1)
		s.cfg.Logf("udp to %s: %v", dst, err)
		guest.Close()
		return
	}
	if !s.track(guest, host) {
		guest.Close()
		host.Close()
		return
	}
	defer s.untrack(guest, host)

	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	var once sync.Once
	stop := func() {
		once.Do(func() {
			guest.Close()
			host.Close()
		})
	}
	relay := func(dst, src net.Conn) {
		defer stop()
		buf := make([]byte, 64<<10)
		for {
			src.SetReadDeadline(time.Now().Add(udpIdle))
			n, err := src.Read(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() && time.Since(time.Unix(0, last.Load())) < udpIdle {
					continue
				}
				return
			}
			last.Store(time.Now().UnixNano())
			// UDP may lose datagrams anyway; a failed write, such as one
			// after an ICMP error, does not end the flow.
			dst.Write(buf[:n])
		}
	}
	done := make(chan struct{})
	go func() {
		relay(guest, host)
		close(done)
	}()
	relay(host, guest)
	<-done
}

// publish carries a connection to a published port to the guest's port:
// to its IPv6 address for a client that came over IPv6, if it has one,
// and to its IPv4 address if the guest refuses it there, as a server
// listening on 0.0.0.0 alone does; to its IPv4 address for the rest.
func (s *Stack) publish(c net.Conn, port uint16) {
	var guest net.Conn
	var err error
	for _, a := range s.cfg.Addresses.guests(overIPv6(c.LocalAddr())) {
		ctx, cancel := context.WithTimeout(s.ctx, dialTimeout)
		guest, err = gonet.DialContextTCP(ctx, s.stack, tcpip.FullAddress{NIC: nicID, Addr: addr(a), Port: port}, protocol(a))
		cancel()
		if err == nil || !refused(err) {
			break
		}
	}
	if err != nil {
		s.cfg.Logf("published port %d: %v", port, err)
		c.Close()
		return
	}
	s.publishedConns.Add(1)
	s.splice(c, guest)
}

// overIPv6 says whether a published port's client, whose connection or
// datagram came to local, came over IPv6: not to an IPv4 address, nor to
// one an IPv6 socket maps an IPv4 client's to.
func overIPv6(local net.Addr) bool {
	switch a := local.(type) {
	case *net.TCPAddr:
		return a.IP.To4() == nil
	case *net.UDPAddr:
		return a.IP.To4() == nil
	}
	return false
}

// refused says whether err, from dialling the guest, is its refusal: a
// reset for the SYN.
func refused(err error) bool {
	return strings.HasSuffix(err.Error(), (&tcpip.ErrConnectionRefused{}).String())
}

// splice copies both ways between two connections, passing on half-closes,
// until both directions are done. An error in either direction ends both.
func (s *Stack) splice(a, b net.Conn) {
	if !s.track(a, b) {
		a.Close()
		b.Close()
		return
	}
	for _, c := range []net.Conn{a, b} {
		if tc, ok := c.(*net.TCPConn); ok {
			tc.SetReadBuffer(hostSocketBuffer)
			tc.SetWriteBuffer(hostSocketBuffer)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go pipe(&wg, a, b)
	go pipe(&wg, b, a)
	wg.Wait()
	a.Close()
	b.Close()
	s.untrack(a, b)
}

func pipe(wg *sync.WaitGroup, dst, src net.Conn) {
	defer wg.Done()
	// Hidden from io.CopyBuffer, the host socket's ReadFrom and WriteTo,
	// which ignore the buffer and copy in 32 KiB.
	if _, err := io.CopyBuffer(struct{ io.Writer }{dst}, struct{ io.Reader }{src}, make([]byte, copyBuffer)); err != nil {
		abort(src)
		abort(dst)
		return
	}
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	} else {
		dst.Close()
	}
}

// abort closes a connection, with a reset where the host's TCP allows it.
func abort(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		tc.SetLinger(0)
	}
	c.Close()
}

func (s *Stack) track(cs ...io.Closer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	for _, c := range cs {
		s.closers[c] = struct{}{}
	}
	return true
}

func (s *Stack) untrack(cs ...io.Closer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range cs {
		delete(s.closers, c)
	}
}
