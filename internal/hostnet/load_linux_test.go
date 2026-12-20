//go:build linux

package hostnet

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The programs load, pass the verifier and attach to a cgroup of the
// test's own, into which the test moves itself: it needs root with CAP_BPF
// and a writable cgroup2 hierarchy, as in a privileged container, and
// skips without. The gateway is the test's own non-loopback address, where
// its "host" servers listen.
// TestPrepareUnderSignals loads the programs while the process is sent
// SIGURG every 50 µs or so, as Go's runtime preempts with it, if far less often, the more often the more CPUs
// are busy: the verifier gives up with EAGAIN on a pending signal, which a
// load must try again, as libbpf does. A build step on host networking
// in a guest of 16 vCPUs failed so, and the failed Prepare then panicked.
func TestPrepareUnderSignals(t *testing.T) {
	gw := ownAddress(t)
	if l, err := Prepare(Params{Gateway: gw}, false, true); err != nil {
		t.Skipf("loading: %v", err)
	} else {
		l.Close()
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				unix.Kill(os.Getpid(), unix.SIGURG)
				time.Sleep(50 * time.Microsecond)
			}
		}
	}()
	for i := 0; i < 200; i++ {
		l, err := Prepare(Params{Gateway: gw}, false, true)
		if err != nil {
			t.Fatalf("load %d: %v", i, err)
		}
		l.Close()
	}
}

func TestLoadAttach(t *testing.T) {
	gw := ownAddress(t)
	dir := "/sys/fs/cgroup/hostnet-test-" + strconv.Itoa(os.Getpid())
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skipf("making a cgroup: %v", err)
	}
	defer os.Remove(dir)
	start := time.Now()
	l, err := Load(dir, Params{Gateway: gw}, true, true)
	if errors.Is(err, unix.EPERM) {
		t.Skipf("loading: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Logf("loaded and attached in %v", time.Since(start))
	if err := os.WriteFile(dir+"/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		t.Fatal(err)
	}
	defer os.WriteFile("/sys/fs/cgroup/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0)

	sockets := func(want func([]Socket) bool) []Socket {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got, err := l.Sockets()
			if err != nil {
				t.Fatal(err)
			}
			if want(got) || time.Now().After(deadline) {
				return got
			}
			woke := make(chan error, 1)
			go func() { woke <- l.Wait() }()
			select {
			case err := <-woke:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Until(deadline)):
			}
		}
	}
	has := func(s Socket) func([]Socket) bool {
		return func(ss []Socket) bool { return slices.Contains(ss, s) }
	}

	// A listener is recorded as it listens, and forgotten as it closes.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	want := Socket{"tcp", port, netip.MustParseAddr("127.0.0.1")}
	if got := sockets(has(want)); !slices.Contains(got, want) {
		t.Errorf("listening on 127.0.0.1:%d: %v", port, got)
	}
	ln.Close()
	if got := sockets(func(ss []Socket) bool { return !has(want)(ss) }); slices.Contains(got, want) {
		t.Errorf("closed, still %v", got)
	}
	// A UDP socket bound to a port it asks for is recorded, in the
	// ephemeral range too; one bound to port 0 is not.
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{Port: 5399})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	eph, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer eph.Close()
	ephPort := eph.LocalAddr().(*net.UDPAddr).Port
	free, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	asked := free.LocalAddr().(*net.UDPAddr).Port
	free.Close()
	fixed, err := net.ListenUDP("udp6", &net.UDPAddr{Port: asked})
	if err != nil {
		t.Fatal(err)
	}
	defer fixed.Close()
	wantUDP := []Socket{{"udp", 5399, netip.IPv4Unspecified()}, {"udp", uint16(asked), netip.IPv6Unspecified()}}
	got := sockets(func(ss []Socket) bool { return has(wantUDP[0])(ss) && has(wantUDP[1])(ss) })
	if len(got) != 2 || !has(wantUDP[0])(got) || !has(wantUDP[1])(got) {
		t.Errorf("UDP, port 0's %d not wanted: %v, want %v", ephPort, got, wantUDP)
	}

	// TCP to loopback with no listener there reaches the gateway's port,
	// and shows loopback as its peer; with one, it reaches that.
	host, err := net.Listen("tcp4", netip.AddrPortFrom(gw, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	hostPort := host.Addr().(*net.TCPAddr).Port
	go serve(host, "host")
	if got, peer := dialRead(t, "127.0.0.1:"+strconv.Itoa(hostPort)); got != "host" || peer != "127.0.0.1:"+strconv.Itoa(hostPort) {
		t.Errorf("to 127.0.0.1 with no listener: %q from %s", got, peer)
	}
	if got, peer := dialRead(t, "[::1]:"+strconv.Itoa(hostPort)); got != "host" || peer != "[::1]:"+strconv.Itoa(hostPort) {
		t.Errorf("to ::1 with no listener: %q from %s", got, peer)
	}
	local, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(hostPort))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	go serve(local, "local")
	if got, _ := dialRead(t, "127.0.0.1:"+strconv.Itoa(hostPort)); got != "local" {
		t.Errorf("to 127.0.0.1 with a listener: %q", got)
	}

	// UDP to loopback reaches the gateway's port, and the answer comes
	// from loopback.
	echo, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(gw, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		buf := make([]byte, 100)
		for {
			n, from, err := echo.ReadFrom(buf)
			if err != nil {
				return
			}
			echo.WriteTo(buf[:n], from)
		}
	}()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	to := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(echo.LocalAddr().(*net.UDPAddr).Port))
	if _, err := c.WriteToUDPAddrPort([]byte("ping"), to); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 100)
	n, from, err := c.ReadFromUDPAddrPort(buf)
	if err != nil || string(buf[:n]) != "ping" || from != to {
		t.Errorf("UDP echo: %q from %s, %v", buf[:n], from, err)
	}
}

func serve(ln net.Listener, says string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		c.Write([]byte(says))
		c.Close()
	}
}

func dialRead(t *testing.T, addr string) (string, string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Errorf("dialling %s: %v", addr, err)
		return "", ""
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 100)
	n, _ := c.Read(buf)
	return string(buf[:n]), c.RemoteAddr().String()
}

// ownAddress is an IPv4 address of the test's own, not loopback.
func ownAddress(t *testing.T) netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() {
			return p.Addr()
		}
	}
	t.Skip("no IPv4 address but loopback")
	return netip.Addr{}
}
