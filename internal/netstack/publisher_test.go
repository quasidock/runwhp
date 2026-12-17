package netstack

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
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

// Ports are added and removed as the publisher serves, as a container on
// the host's network listens and stops: all of a call's, or none, and a
// connection made through a port removed goes on.
func TestPublisherAddRemove(t *testing.T) {
	g := newGuest(t, Config{})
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
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	p, err := Publish(nil, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetTarget(g.host)

	pair := []Port{{Host: netip.MustParseAddrPort("127.0.0.1:0"), Guest: 8080}}
	if HasIPv6Loopback() {
		pair = append(pair, Port{Host: netip.MustParseAddrPort("[::1]:0"), Guest: 8080})
	}
	added, err := p.Add(pair)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != len(pair) || added[0].Random() || added[len(added)-1].Host.Port() != added[0].Host.Port() {
		t.Fatalf("added %v", added)
	}
	if got := p.Ports(); len(got) != len(pair) || got[0] != added[0] {
		t.Errorf("Ports %v, added %v", got, added)
	}
	echo := func(c net.Conn, says string) {
		t.Helper()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		got := make([]byte, len(says))
		if _, err := c.Write([]byte(says)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(c, got); err != nil || string(got) != says {
			t.Fatalf("echo %q: %q %v", says, got, err)
		}
	}
	var live []net.Conn
	for _, a := range added {
		c, err := net.DialTimeout("tcp", a.Host.String(), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		echo(c, "before "+a.Host.String())
		live = append(live, c)
	}

	// A port taken on the host fails the call, and opens none of its
	// ports.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := free.Addr().String()
	free.Close()
	_, err = p.Add([]Port{
		{Host: netip.MustParseAddrPort(freeAddr), Guest: 9090},
		{Host: netip.MustParseAddrPort(busy.Addr().String()), Guest: 9090},
	})
	if err == nil || !strings.Contains(err.Error(), "publishing port "+busy.Addr().String()+"->9090/tcp") {
		t.Errorf("busy port: %v", err)
	}
	if got := p.Ports(); len(got) != len(pair) {
		t.Errorf("after a failed Add: %v", got)
	}
	if c, err := net.DialTimeout("tcp", freeAddr, time.Second); err == nil {
		c.Close()
		t.Errorf("%s left open by a failed Add", freeAddr)
	}

	// UDP's port of the same number is another port.
	udp, err := p.Add([]Port{{Host: netip.MustParseAddrPort("127.0.0.1:0"), Guest: 8080, Proto: "udp"}})
	if err != nil || len(udp) != 1 {
		t.Fatalf("udp: %v %v", udp, err)
	}
	if got := p.Remove(8080, "udp"); len(got) != 1 || got[0] != udp[0] {
		t.Errorf("Remove udp: %v, added %v", got, udp)
	}

	if got := p.Remove(8080, "tcp"); len(got) != len(pair) || got[0] != added[0] {
		t.Errorf("Remove tcp: %v, added %v", got, added)
	}
	if got := p.Ports(); len(got) != 0 {
		t.Errorf("Ports after Remove: %v", got)
	}
	for _, a := range added {
		if c, err := net.DialTimeout("tcp", a.Host.String(), time.Second); err == nil {
			c.Close()
			t.Errorf("%s still published", a.Host)
		}
	}
	for i, c := range live {
		echo(c, "after "+added[i].Host.String())
	}
	if got := p.Remove(8080, "tcp"); got != nil {
		t.Errorf("Remove again: %v", got)
	}

	// The port can be published again, as the guest listens again.
	again, err := p.Add(pair[:1])
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", again[0].Host.String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	echo(c, "again")

	p.Close()
	if _, err := p.Add(pair[:1]); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Add after Close: %v", err)
	}
}
