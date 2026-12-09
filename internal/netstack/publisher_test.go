package netstack

import (
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

// A publisher's ports reach the guest through the stack it targets, which
// can change, as a container's gateway network does; with none, a
// connection is closed.
func TestPublisherTarget(t *testing.T) {
	serve := func(g *guest, says string) {
		ln, err := gonet.ListenTCP(g.stack, full(Guest, 8080), ipv4.ProtocolNumber)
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
				c.Write([]byte(says))
				c.Close()
			}
		}()
	}
	a, b := newGuest(t, Config{}), newGuest(t, Config{})
	serve(a, "a")
	serve(b, "b")
	p, err := Publish([]Port{{Host: netip.MustParseAddrPort("127.0.0.1:0"), Guest: 8080}}, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ports := p.Ports()
	if len(ports) != 1 || ports[0].Random() {
		t.Fatalf("ports %v", ports)
	}
	read := func() string {
		t.Helper()
		c, err := net.DialTimeout("tcp", ports[0].Host.String(), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(c)
		return string(got)
	}
	if got := read(); got != "" {
		t.Errorf("with no target: %q", got)
	}
	p.SetTarget(a.host)
	if got := read(); got != "a" {
		t.Errorf("targeting a: %q", got)
	}
	p.SetTarget(b.host)
	if got := read(); got != "b" {
		t.Errorf("targeting b: %q", got)
	}
	p.SetTarget(nil)
	if got := read(); got != "" {
		t.Errorf("with no target again: %q", got)
	}
	// The stack's own ports are not its: a stack made without any reports
	// none.
	if got := a.host.Published(); len(got) != 0 {
		t.Errorf("a stack without ports publishes %v", got)
	}
}
