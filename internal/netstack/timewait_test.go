package netstack

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// dialFrom connects from port, as SO_REUSEADDR lets a Linux guest's nc -p
// do as soon as its side of the connection before has closed.
func (g *guest) dialFrom(ctx context.Context, port uint16, to netip.AddrPort) (*gonet.TCPConn, error) {
	var wq waiter.Queue
	ep, terr := g.stack.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &wq)
	if terr != nil {
		return nil, errors.New(terr.String())
	}
	ep.SocketOptions().SetReuseAddress(true)
	entry, writable := waiter.NewChannelEntry(waiter.WritableEvents)
	wq.EventRegister(&entry)
	defer wq.EventUnregister(&entry)
	if terr := ep.Bind(tcpip.FullAddress{NIC: 1, Port: port}); terr != nil {
		ep.Close()
		return nil, errors.New(terr.String())
	}
	terr = ep.Connect(full(to.Addr(), to.Port()))
	if _, ok := terr.(*tcpip.ErrConnectStarted); ok {
		select {
		case <-ctx.Done():
			ep.Close()
			return nil, ctx.Err()
		case <-writable:
		}
		terr = ep.LastError()
	}
	if terr != nil {
		ep.Close()
		return nil, errors.New(terr.String())
	}
	return gonet.NewTCPConn(&wq, ep), nil
}

// closeFirstServer answers each connection's first line and closes it at
// once, so that the stack closes first and keeps the connection in
// TIME-WAIT.
func closeFirstServer(t *testing.T) net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if _, err := bufio.NewReader(c).ReadString('\n'); err == nil {
					c.Write([]byte("ok\n"))
				}
			}()
		}
	}()
	return ln
}

// TestReconnectInTimeWait connects again and again from one port to one
// place, at times around the end of the TIME-WAIT of the connection
// before: a SYN that came during it waited for the guest's retry, a second
// on, and one that came as it ended was refused. The guest is sent no
// reset: Linux sends its SYN again soon after one.
func TestReconnectInTimeWait(t *testing.T) {
	timeWait = 60 * time.Millisecond
	t.Cleanup(func() { timeWait = 200 * time.Millisecond })
	ln := closeFirstServer(t)
	r := &redirect{target: ln.Addr().String()}
	var resets atomic.Int32
	g := newGuestWith(t, Config{Dial: r.dial}, 0, func(frame []byte) {
		ip := header.IPv4(frame[header.EthernetMinimumSize:])
		if header.Ethernet(frame).Type() == header.IPv4ProtocolNumber && ip.TransportProtocol() == header.TCPProtocolNumber &&
			header.TCP(ip.Payload()).Flags()&header.TCPFlagRst != 0 {
			resets.Add(1)
		}
	})
	// The guest's side closes second, but gVisor keeps it a while too.
	gtw := tcpip.TCPTimeWaitTimeoutOption(time.Millisecond)
	if err := g.stack.SetTransportProtocolOption(tcp.ProtocolNumber, &gtw); err != nil {
		t.Fatal(err)
	}
	to := netip.MustParseAddrPort("192.0.2.7:80")
	const port = 40000
	for i := 0; i < 30; i++ {
		start := time.Now()
		var c *gonet.TCPConn
		var err error
		for try := 0; ; try++ {
			if try == 2000 {
				for _, ep := range g.stack.RegisteredEndpoints() {
					if e, ok := ep.(*tcp.Endpoint); ok {
						t.Logf("guest endpoint %+v in %v", e.TransportEndpointInfo.ID, e.EndpointState())
					}
				}
				for _, ep := range g.host.stack.RegisteredEndpoints() {
					if e, ok := ep.(*tcp.Endpoint); ok {
						t.Logf("host endpoint %+v in %v", e.TransportEndpointInfo.ID, e.EndpointState())
					}
				}
				t.Fatalf("connection %d: port still in use after %v", i, time.Since(start))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			c, err = g.dialFrom(ctx, port, to)
			cancel()
			if err == nil || !strings.Contains(err.Error(), "port is in use") && !strings.Contains(err.Error(), "bad local address") {
				break
			}
			time.Sleep(time.Millisecond) // the guest's own side still closing
		}
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		if took := time.Since(start); took > 500*time.Millisecond {
			t.Errorf("connection %d took %v: its SYN waited for a retry", i, took)
		}
		c.Write([]byte("hello\n"))
		if b, err := io.ReadAll(c); err != nil || string(b) != "ok\n" {
			t.Fatalf("connection %d: read %q, %v", i, b, err)
		}
		c.Close()
		// Next time from 0 to 1.5 TIME-WAITs on, as the guest's side closes.
		time.Sleep(time.Duration(i%16) * timeWait / 10)
	}
	if n := resets.Load(); n != 0 {
		t.Errorf("the guest was sent %d resets", n)
	}
	if n := g.host.timeWaitReused.Load(); n == 0 {
		t.Error("no connection in TIME-WAIT was reused")
	} else {
		t.Logf("%d connections in TIME-WAIT reused", n)
	}
}
