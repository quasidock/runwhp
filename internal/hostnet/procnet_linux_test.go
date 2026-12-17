//go:build linux

package hostnet

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

// Listening finds the test's own listeners, as /proc/net lists them.
func TestListening(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pc, err := net.ListenUDP("udp", &net.UDPAddr{Port: 5398})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	got, err := Listening(32768, 60999)
	if err != nil {
		t.Fatal(err)
	}
	tcp := Socket{"tcp", uint16(ln.Addr().(*net.TCPAddr).Port), netip.MustParseAddr("127.0.0.1")}
	if !slices.Contains(got, tcp) || !slices.ContainsFunc(got, func(s Socket) bool { return s.Proto == "udp" && s.Port == 5398 }) {
		t.Errorf("%v, want %v and UDP 5398", got, tcp)
	}
}
