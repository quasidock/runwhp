package vmm

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
)

// freePort is a TCP port free on 127.0.0.1 a moment ago.
func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// freeUDPPort is freePort for UDP: Windows reserves ranges of ports for each
// protocol, which nothing else may bind.
func freeUDPPort(t *testing.T) uint16 {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return uint16(c.LocalAddr().(*net.UDPAddr).Port)
}

// Without addresses, ports are published on the default ones, found with
// the first port.
func TestHostPortsDefaultAddresses(t *testing.T) {
	h := newHostPorts(nil, nil, t.Logf)
	defer h.close()
	port := freePort(t)
	h.deliver(&guestspec.ListenChange{Add: []guestspec.Listener{{Proto: "tcp", Port: port}}})
	for deadline := time.Now().Add(5 * time.Second); fmt.Sprint(h.published()) != fmt.Sprintf("[{tcp %d}]", port); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("published %v", h.published())
		}
	}
	h.mu.Lock()
	addrs := fmt.Sprint(h.addrs)
	h.mu.Unlock()
	want, _ := netstack.DefaultPublishAddresses()
	if addrs != fmt.Sprint(want) {
		t.Errorf("published on %s, want %v", addrs, want)
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

// Ports init reports are published on the same ports as they come, and
// withdrawn as they go; one the host holds stays the container's own, and
// the log says so, as it does for each port.
func TestHostPorts(t *testing.T) {
	var mu sync.Mutex
	var log []string
	logf := func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, fmt.Sprintf(f, a...))
	}
	h := newHostPorts([]netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil, logf)
	defer h.close()
	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := fmt.Sprint(h.published())
			if got == want || time.Now().After(deadline) {
				if got != want {
					t.Errorf("published %s, want %s", got, want)
				}
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	listening := func(port uint16) bool {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	}

	a, b := freePort(t), freeUDPPort(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	taken := uint16(busy.Addr().(*net.TCPAddr).Port)
	h.deliver(&guestspec.ListenChange{Add: []guestspec.Listener{{Proto: "tcp", Port: a}, {Proto: "tcp", Port: taken}}})
	h.deliver(&guestspec.ListenChange{Add: []guestspec.Listener{{Proto: "udp", Port: b}}})
	waitFor(fmt.Sprintf("[{tcp %d} {udp %d}]", a, b))
	if !listening(a) {
		t.Errorf("port %d is not published", a)
	}
	h.deliver(&guestspec.ListenChange{Remove: []guestspec.Listener{{Proto: "tcp", Port: a}, {Proto: "tcp", Port: taken}}})
	waitFor(fmt.Sprintf("[{udp %d}]", b))
	if listening(a) {
		t.Errorf("port %d is still published", a)
	}
	mu.Lock()
	text := strings.Join(log, "\n")
	mu.Unlock()
	for _, want := range []string{
		fmt.Sprintf("host network: published port %d/tcp on 127.0.0.1", a),
		fmt.Sprintf("host network: port %d/tcp stays the container's own: publishing port 127.0.0.1:%d->%d/tcp", taken, taken, taken),
		fmt.Sprintf("host network: published port %d/udp on 127.0.0.1", b),
		fmt.Sprintf("host network: withdrew port %d/tcp", a),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("log lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, fmt.Sprintf("withdrew port %d/tcp", taken)) {
		t.Errorf("withdrew a port never published:\n%s", text)
	}

	// Once closed, nothing is published, and changes are dropped.
	h.close()
	if listening(a) {
		t.Errorf("port %d published after close", a)
	}
	h.deliver(&guestspec.ListenChange{Add: []guestspec.Listener{{Proto: "tcp", Port: a}}})
	time.Sleep(50 * time.Millisecond)
	if listening(a) {
		t.Errorf("port %d published after close", a)
	}
}

// Past maxHostPorts, ports stay the container's own, said once, until
// some are withdrawn.
func TestHostPortsCap(t *testing.T) {
	var log []string
	h := newHostPorts([]netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil, func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) })
	defer h.close()
	for i := range maxHostPorts {
		h.ports[guestspec.Listener{Proto: "udp", Port: uint16(40000 + i)}] = true
	}
	extra := []guestspec.Listener{{Proto: "tcp", Port: freePort(t)}, {Proto: "tcp", Port: freePort(t)}}
	h.apply(&guestspec.ListenChange{Add: extra})
	if len(h.ports) != maxHostPorts || len(log) != 1 || !strings.Contains(log[0], "as many as it can") {
		t.Errorf("%d published; log %q", len(h.ports), log)
	}
	// One withdrawn makes room, for a port listened on again.
	delete(h.ports, guestspec.Listener{Proto: "udp", Port: 40000})
	h.apply(&guestspec.ListenChange{Remove: extra[:1]})
	h.apply(&guestspec.ListenChange{Add: extra[:1]})
	if !h.ports[extra[0]] {
		t.Errorf("%v not published once there was room; log %q", extra[0], log)
	}
}
