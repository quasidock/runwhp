// Package ctrllink is the link between a runwhp and the init of a guest
// whose kernel has no virtio sockets, FreeBSD's: TCP over a network device
// of its own, which init keeps to itself. Its ports are guestspec's vsock
// ports, and it is dialled and listened on as virtio.Vsock is.
//
// The host's end is a network stack with one address that answers on the
// ports runwhp listens on and nowhere else: nothing the guest sends goes on
// to the host's network, or to its loopback.
package ctrllink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/virtio"
)

const (
	nicID = 1
	// queued is how many frames may wait for the guest.
	queued = 1024
	// receiveBufferMax is the most a connection's receive buffer grows to.
	receiveBufferMax = 8 << 20
)

// hostMAC is the host end's address on the link.
var hostMAC = tcpip.LinkAddress("\x02\x52\x57\x48\x50\xfe")

// Link is the host's end of the link.
type Link struct {
	dev    *virtio.Net
	stack  *stack.Stack
	link   *channel.Endpoint
	ctx    context.Context
	cancel context.CancelFunc
	loops  sync.WaitGroup
	// self and peer are the two ends' addresses.
	self, peer tcpip.Address

	closeOnce sync.Once

	mu   sync.Mutex
	open int           // connections not closed by their user
	idle chan struct{} // closed as open gets to 0, for Wait

	in, out, dropped, dialled, accepted atomic.Uint64
}

// New makes the link. Its device goes into the guest.
func New() (*Link, error) {
	mac, err := net.ParseMAC(guestspec.LinkMAC)
	if err != nil {
		return nil, err
	}
	l := &Link{dev: &virtio.Net{MAC: [6]byte(mac), MTU: guestspec.LinkMTU}}
	l.dev.RecvParts = func(parts [][]byte, _ virtio.Offload) { l.inject(parts) }
	if err := l.start(guestspec.LinkHost, guestspec.LinkGuest, hostMAC, l.dev.GuestChecksums, l.dev.Deliver); err != nil {
		return nil, err
	}
	return l, nil
}

// start makes the stack, with address self on the link with peer, which
// sends its frames through output.
func (l *Link) start(self, peer string, mac tcpip.LinkAddress, guestChecksums func() bool, output func(frame []byte)) error {
	st := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
	})
	l.stack = st
	l.link = channel.New(queued, guestspec.LinkMTU+header.EthernetMinimumSize, mac)
	prefix := netip.MustParsePrefix(self)
	host := tcpip.AddrFrom4(prefix.Addr().As4())
	l.self, l.peer = host, tcpip.AddrFrom4(netip.MustParsePrefix(peer).Addr().As4())
	fail := func(what string, err tcpip.Error) error {
		st.Destroy()
		return fmt.Errorf("the control link's %s: %s", what, err)
	}
	if err := st.CreateNIC(nicID, ethernet.New(&endpoint{l.link, guestChecksums})); err != nil {
		return fail("device", err)
	}
	if err := st.AddProtocolAddress(nicID, tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: host, PrefixLen: prefix.Bits()}}, stack.AddressProperties{}); err != nil {
		return fail("address", err)
	}
	st.SetRouteTable([]tcpip.Route{{Destination: tcpip.AddressWithPrefix{Address: host, PrefixLen: prefix.Bits()}.Subnet(), NIC: nicID}})
	sack := tcpip.TCPSACKEnabled(true)
	st.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	moderate := tcpip.TCPModerateReceiveBufferOption(true)
	st.SetTransportProtocolOption(tcp.ProtocolNumber, &moderate)
	var rcv tcpip.TCPReceiveBufferSizeRangeOption
	if err := st.TransportProtocolOption(tcp.ProtocolNumber, &rcv); err != nil {
		return fail("buffers", err)
	}
	rcv.Max = max(rcv.Max, receiveBufferMax)
	if err := st.SetTransportProtocolOption(tcp.ProtocolNumber, &rcv); err != nil {
		return fail("buffers", err)
	}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	l.loops.Add(1)
	go func() {
		defer l.loops.Done()
		for {
			pkt := l.link.ReadContext(l.ctx)
			if pkt == nil {
				return
			}
			frame := virtio.GetFrame(pkt.Size())[:0]
			for _, b := range pkt.AsSlices() {
				frame = append(frame, b...)
			}
			pkt.DecRef()
			l.out.Add(1)
			output(frame)
		}
	}()
	return nil
}

// endpoint is the stack's end of the device. The guest is the only sender,
// so the stack checks no checksums, and fills none in for a guest that
// takes frames without them.
type endpoint struct {
	*channel.Endpoint
	guestChecksums func() bool
}

func (e *endpoint) Capabilities() stack.LinkEndpointCapabilities {
	c := e.Endpoint.Capabilities() | stack.CapabilityRXChecksumOffload
	if e.guestChecksums != nil && e.guestChecksums() {
		c |= stack.CapabilityTXChecksumOffload
	}
	return c
}

// inject hands the stack a frame from the guest, in parts it copies.
func (l *Link) inject(parts [][]byte) {
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	if size > guestspec.LinkMTU+header.EthernetMinimumSize || l.ctx.Err() != nil {
		l.dropped.Add(1)
		return
	}
	v := buffer.NewViewSize(size)
	b := v.AsSlice()
	n := 0
	for _, p := range parts {
		n += copy(b[n:], p)
	}
	l.in.Add(1)
	pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithView(v)})
	l.link.InjectInbound(0, pkt)
	pkt.DecRef()
}

// Device is the guest's end.
func (l *Link) Device() virtio.Device { return l.dev }

// Conn is a connection with init, each of whose ways ends by itself.
type Conn interface {
	net.Conn
	// CloseWrite ends what this end sends.
	CloseWrite() error
}

// conn is a connection the link counts until its user closes it.
type conn struct {
	*gonet.TCPConn
	l    *Link
	once sync.Once
}

func (l *Link) conn(c *gonet.TCPConn) Conn {
	l.mu.Lock()
	l.open++
	l.mu.Unlock()
	return &conn{TCPConn: c, l: l}
}

func (c *conn) Close() error {
	err := c.TCPConn.Close()
	c.once.Do(func() {
		l := c.l
		l.mu.Lock()
		if l.open--; l.open == 0 && l.idle != nil {
			close(l.idle)
			l.idle = nil
		}
		l.mu.Unlock()
	})
	return err
}

// Wait waits, once the guest has stopped, until whoever uses the link's
// connections has closed them, up to limit, and reports whether they have:
// what init sent before it ended may still wait to be read.
func (l *Link) Wait(limit time.Duration) bool {
	l.mu.Lock()
	if l.open == 0 {
		l.mu.Unlock()
		return true
	}
	if l.idle == nil {
		l.idle = make(chan struct{})
	}
	idle := l.idle
	l.mu.Unlock()
	select {
	case <-idle:
		return true
	case <-time.After(limit):
		return false
	}
}

// Dial connects to the port init listens on.
func (l *Link) Dial(ctx context.Context, port uint32) (Conn, error) {
	if port == 0 || port > 65535 {
		return nil, fmt.Errorf("the control link has no port %d", port)
	}
	// As the context's end does, the link's fails the dial.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(l.ctx, func() { cancel(net.ErrClosed) })()
	c, err := gonet.DialContextTCP(ctx, l.stack, tcpip.FullAddress{NIC: nicID, Addr: l.peer, Port: uint16(port)}, ipv4.ProtocolNumber)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(err, context.Canceled) {
			err = cause
		}
		return nil, err
	}
	l.dialled.Add(1)
	return l.conn(c), nil
}

// Listener takes the connections init makes to a port.
type Listener struct {
	l  *Link
	ln *gonet.TCPListener
}

// Listen takes connections to port from init.
func (l *Link) Listen(port uint32) (*Listener, error) {
	if port == 0 || port > 65535 {
		return nil, fmt.Errorf("the control link has no port %d", port)
	}
	ln, err := gonet.ListenTCP(l.stack, tcpip.FullAddress{NIC: nicID, Addr: l.self, Port: uint16(port)}, ipv4.ProtocolNumber)
	if err != nil {
		return nil, fmt.Errorf("listening on the control link: %w", err)
	}
	return &Listener{l, ln}, nil
}

// Accept waits for the next connection.
func (ln *Listener) Accept() (Conn, error) {
	c, err := ln.ln.Accept()
	if err != nil {
		return nil, err
	}
	ln.l.accepted.Add(1)
	return ln.l.conn(c.(*gonet.TCPConn)), nil
}

// Close stops taking connections.
func (ln *Listener) Close() error {
	ln.ln.Shutdown() // wakes Accept
	return ln.ln.Close()
}

// Close ends the link and what is connected over it.
func (l *Link) Close() {
	l.closeOnce.Do(func() {
		l.cancel()
		l.stack.Close()
		l.link.Close()
		l.loops.Wait()
	})
}

// Stats summarises what the link carried.
func (l *Link) Stats() string {
	return fmt.Sprintf("control link: %d frames in, %d out, %d dropped, %d connections to init, %d from it",
		l.in.Load(), l.out.Load(), l.dropped.Load(), l.dialled.Load(), l.accepted.Load())
}

var _ io.Closer = (*Listener)(nil)
