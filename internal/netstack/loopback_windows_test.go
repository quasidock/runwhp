package netstack

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// The gateway reaches a host server that listens on ::1 alone, as one
// bound to localhost by Node 17 or later does, or on 127.0.0.1 or both, at
// 127.0.0.1; UDP's as TCP's.
func TestHostLoopback(t *testing.T) {
	if !HasIPv6Loopback() {
		t.Skip("the host has no IPv6")
	}
	v4, v6 := netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()
	only6, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer only6.Close()
	p6 := uint16(only6.Addr().(*net.TCPAddr).Port)
	only4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer only4.Close()
	p4 := uint16(only4.Addr().(*net.TCPAddr).Port)
	both, err := net.Listen("tcp", "[::1]:"+fmt.Sprint(p4+0))
	if err == nil {
		defer both.Close() // p4 on ::1 too
	}
	u6, err := net.ListenPacket("udp", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer u6.Close()
	pu6 := uint16(u6.LocalAddr().(*net.UDPAddr).Port)
	// :: alone, and :: for both families, which Windows lists as 0.0.0.0
	// too.
	all6, err := net.Listen("tcp6", "[::]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer all6.Close()
	pall6 := uint16(all6.Addr().(*net.TCPAddr).Port)
	dual, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer dual.Close()
	pdual := uint16(dual.Addr().(*net.TCPAddr).Port)
	for _, c := range []struct {
		udp  bool
		port uint16
		want netip.Addr
	}{{false, p6, v6}, {false, p4, v4}, {true, pu6, v6}, {false, pall6, v6}, {false, pdual, v4}, {true, p6, v4}} {
		if got := hostLoopback(c.udp, c.port); got != c.want {
			t.Errorf("udp %v port %d: %v, want %v", c.udp, c.port, got, c.want)
		}
	}
	// Nothing listening: 127.0.0.1, refused as before.
	only6.Close()
	if got := hostLoopback(false, p6); got != v4 {
		t.Errorf("nothing listening: %v", got)
	}

	// And a guest's connection to the gateway gets there.
	srv, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go func() {
		c, err := srv.Accept()
		if err == nil {
			io.Copy(c, c)
			c.Close()
		}
	}()
	g := newGuest(t, Config{HostGateway: true})
	c, err := g.dialTCP(netip.AddrPortFrom(Gateway, uint16(srv.Addr().(*net.TCPAddr).Port)), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("to ::1"))
	c.CloseWrite()
	if got, _ := io.ReadAll(c); string(got) != "to ::1" {
		t.Errorf("got %q", got)
	}
}
