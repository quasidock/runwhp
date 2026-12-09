package netstack

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
)

func port(s string, guest uint16, proto string) Port {
	return Port{Host: netip.MustParseAddrPort(s), Guest: guest, Proto: proto}
}

// Random ports are grouped by guest port and protocol, an address at most
// once in a group.
func TestPairGroups(t *testing.T) {
	ps := []Port{
		port("127.0.0.1:0", 80, ""), port("[::1]:0", 80, ""), port("127.0.0.1:8080", 80, ""),
		port("127.0.0.1:0", 53, "udp"), port("[::1]:0", 53, "udp"), port("127.0.0.1:0", 53, ""),
		port("127.0.0.1:0", 80, ""), port("[::1]:0", 80, ""),
	}
	if got, want := fmt.Sprint(pairGroups(ps)), "[[0 1] [3 4] [5] [6 7]]"; got != want {
		t.Errorf("groups %s, want %s", got, want)
	}
}

// A port's random IPv4 and IPv6 bindings get one host port, as Docker's do,
// UDP's as TCP's.
func TestListenPublishedPairs(t *testing.T) {
	if !HasIPv6Loopback() {
		t.Skip("the host has no IPv6")
	}
	ps := []Port{port("127.0.0.1:0", 80, ""), port("[::1]:0", 80, ""), port("127.0.0.1:0", 53, "udp"), port("[::1]:0", 53, "udp")}
	socks, err := listenPublished(ps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, s := range socks {
			s.close()
		}
	}()
	if socks[0].port() == 0 || socks[0].port() != socks[1].port() || socks[2].port() == 0 || socks[2].port() != socks[3].port() {
		t.Errorf("ports %d %d %d %d", socks[0].port(), socks[1].port(), socks[2].port(), socks[3].port())
	}
}

// A group whose port is taken on one address tries another, and gives up
// after pairTries; a port given that is taken fails at once.
func TestListenPublishedRetries(t *testing.T) {
	real := listenTCP
	defer func() { listenTCP = real }()
	var asked []string
	busy := 0
	listenTCP = func(a netip.AddrPort) (net.Listener, error) {
		asked = append(asked, a.String())
		if a.Port() != 0 && a.Addr() == netip.MustParseAddr("10.9.9.9") && busy > 0 {
			busy--
			return nil, &net.OpError{Op: "listen", Net: "tcp", Err: wsaeAddrInUse}
		}
		if a.Addr() == netip.MustParseAddr("10.9.9.9") {
			a = netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), a.Port())
		}
		return real(a)
	}
	ps := []Port{port("127.0.0.1:0", 80, ""), port("10.9.9.9:0", 80, "")}

	busy = 2
	socks, err := listenPublished(ps)
	if err != nil {
		t.Fatal(err)
	}
	if socks[0].port() != socks[1].port() || len(asked) != 6 {
		t.Errorf("ports %d %d, asked %q", socks[0].port(), socks[1].port(), asked)
	}
	for _, s := range socks {
		s.close()
	}

	busy, asked = 100, nil
	if _, err := listenPublished(ps); err == nil || !strings.Contains(err.Error(), "publishing port") || len(asked) != 2*pairTries {
		t.Errorf("always busy: %v, asked %d", err, len(asked))
	}
}

// A port given that is taken fails the lot, and closes what was opened.
func TestListenPublishedBusy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := free.Addr().String()
	free.Close()
	ps := []Port{port(freeAddr, 81, ""), port(ln.Addr().String(), 80, "")}
	if _, err := listenPublished(ps); err == nil || !strings.Contains(err.Error(), "publishing port "+ln.Addr().String()) {
		t.Fatalf("busy: %v", err)
	}
	again, err := net.Listen("tcp", freeAddr)
	if err != nil {
		t.Errorf("the first port was left open: %v", err)
	} else {
		again.Close()
	}
}
