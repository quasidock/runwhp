package netstack

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
	"unsafe"
)

func TestICMPv6EchoReplyLayout(t *testing.T) {
	var r icmpv6EchoReply
	if off := unsafe.Offsetof(r.Address); off != 6 {
		t.Errorf("Address at %d, want 6", off)
	}
	if off := unsafe.Offsetof(r.Status); off != 28 {
		t.Errorf("Status at %d, want 28", off)
	}
	if size := unsafe.Sizeof(r); size != 36 {
		t.Errorf("size %d, want 36", size)
	}
}

// The system's pinger reaches the host's loopback addresses, IPv4 and
// IPv6, unelevated, and its replies come from them with the data sent.
func TestSystemPinger(t *testing.T) {
	ping := systemPinger()
	targets := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	if HasIPv6Loopback() {
		targets = append(targets, netip.IPv6Loopback())
	}
	for _, dst := range targets {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		start := time.Now()
		r, err := ping(ctx, Echo{Dst: dst, TTL: 64, Data: []byte("runwhp ping"), Timeout: 2 * time.Second})
		cancel()
		if err != nil {
			t.Errorf("%s: %v", dst, err)
			continue
		}
		if r.From != dst || r.TTLExpired {
			t.Errorf("%s: reply %+v", dst, r)
		}
		t.Logf("%s answered in %v", dst, time.Since(start))
	}
	// An address the host has no route to, as on hosts without IPv6
	// beyond them, this one's included.
	if !HostHasIPv6() {
		_, err := ping(context.Background(), Echo{Dst: netip.MustParseAddr("2001:db8::1"), TTL: 64, Timeout: 2 * time.Second})
		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("2001:db8::1 without an IPv6 route: %v", err)
		}
	}
}
