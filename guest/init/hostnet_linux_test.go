//go:build linux

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hostnet"
)

func sock(proto, addr string) hostnet.Socket {
	a := netip.MustParseAddrPort(addr)
	return hostnet.Socket{Proto: proto, Port: a.Port(), Addr: a.Addr()}
}

// A port is published if something listens on it beyond loopback, or at
// IPv4 loopback alone, which DNAT reaches; not if ::1 alone serves it.
func TestListening(t *testing.T) {
	ports, rules := listening([]hostnet.Socket{
		sock("tcp", "0.0.0.0:80"),
		sock("tcp", "127.0.0.1:80"),
		sock("tcp", "[::]:443"),
		sock("tcp", "127.0.0.2:8080"),
		sock("tcp", "127.0.0.1:8080"),
		sock("tcp", "[::1]:8080"),
		sock("tcp", "[::1]:9000"),
		sock("tcp", "[::ffff:127.0.0.1]:9001"),
		sock("tcp", "10.0.2.15:9002"),
		sock("udp", "127.0.0.1:5353"),
		sock("udp", "0.0.0.0:5354"),
	})
	var got []guestspec.Listener
	for p := range ports {
		got = append(got, p)
	}
	sortListeners(got)
	if s := fmt.Sprint(got); s != "[{tcp 80} {tcp 443} {tcp 8080} {tcp 9001} {tcp 9002} {udp 5353} {udp 5354}]" {
		t.Errorf("ports %s", s)
	}
	if s := fmt.Sprint(rules); s != "[{6 8080 127.0.0.1} {6 9001 127.0.0.1} {17 5353 127.0.0.1}]" {
		t.Errorf("rules %s", s)
	}
}

// The tracker passes on what changes, the DNAT rules before the ports they
// serve, and nothing when nothing does.
func TestListenTracker(t *testing.T) {
	var log []string
	tr := &listenTracker{
		guest: netip.MustParseAddr("10.0.2.15"),
		send: func(c *guestspec.ListenChange) {
			log = append(log, fmt.Sprintf("send +%v -%v", c.Add, c.Remove))
		},
		apply: func(rs []dnatRule) error {
			log = append(log, fmt.Sprintf("dnat %v", rs))
			return nil
		},
	}
	for _, step := range []struct {
		socks []hostnet.Socket
		want  string
	}{
		{[]hostnet.Socket{sock("tcp", "0.0.0.0:80")}, "[send +[{tcp 80}] -[]]"},
		{[]hostnet.Socket{sock("tcp", "0.0.0.0:80"), sock("tcp", "[::]:80")}, "[]"},
		{[]hostnet.Socket{sock("tcp", "0.0.0.0:80"), sock("tcp", "127.0.0.1:3000"), sock("udp", "0.0.0.0:53")},
			"[dnat [{6 3000 127.0.0.1}] send +[{tcp 3000} {udp 53}] -[]]"},
		{[]hostnet.Socket{sock("tcp", "127.0.0.1:3000")}, "[send +[] -[{tcp 80} {udp 53}]]"},
		{nil, "[dnat [] send +[] -[{tcp 3000}]]"},
	} {
		log = nil
		tr.update(step.socks)
		if got := fmt.Sprint(log); got != step.want {
			t.Errorf("%v: %s, want %s", step.socks, got, step.want)
		}
	}
}

// The batch makes the table afresh: made if missing and removed, then,
// with rules, made again with its chain and a rule each.
func TestHostNetDNATBatch(t *testing.T) {
	nft := func(m uint16) uint16 { return unix.NFNL_SUBSYS_NFTABLES<<8 | m }
	for _, c := range []struct {
		rules []dnatRule
		want  []uint16
	}{
		{nil, []uint16{unix.NFNL_MSG_BATCH_BEGIN, nft(unix.NFT_MSG_NEWTABLE), nft(unix.NFT_MSG_DELTABLE), unix.NFNL_MSG_BATCH_END}},
		{[]dnatRule{{unix.IPPROTO_TCP, 3000, netip.MustParseAddr("127.0.0.1")}, {unix.IPPROTO_UDP, 5353, netip.MustParseAddr("127.0.0.5")}},
			[]uint16{unix.NFNL_MSG_BATCH_BEGIN, nft(unix.NFT_MSG_NEWTABLE), nft(unix.NFT_MSG_DELTABLE), nft(unix.NFT_MSG_NEWTABLE),
				nft(unix.NFT_MSG_NEWCHAIN), nft(unix.NFT_MSG_NEWRULE), nft(unix.NFT_MSG_NEWRULE), unix.NFNL_MSG_BATCH_END}},
	} {
		batch, acks := hostNetDNATBatch(netip.MustParseAddr("10.0.2.15"), c.rules)
		msgs, err := syscall.ParseNetlinkMessage(batch)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != len(c.want) || acks != len(c.want)-2 {
			t.Fatalf("%d rules: %d messages, %d acks", len(c.rules), len(msgs), acks)
		}
		for i, m := range msgs {
			if m.Header.Type != c.want[i] {
				t.Errorf("%d rules, message %d: type %#x, want %#x", len(c.rules), i, m.Header.Type, c.want[i])
			}
		}
		for i, r := range c.rules {
			rule := msgs[5+i].Data
			to := r.to.As4()
			if !bytes.Contains(rule, binary.BigEndian.AppendUint16(nil, r.port)) || !bytes.Contains(rule, to[:]) ||
				!bytes.Contains(rule, []byte{10, 0, 2, 15}) || !bytes.Contains(rule, []byte("nat\x00")) {
				t.Errorf("rule %d does not DNAT 10.0.2.15:%d to %s", i, r.port, r.to)
			}
		}
	}
}

func TestHostNetAddrs(t *testing.T) {
	gw, guest, err := hostNetAddrs([]guestspec.Network{{Address: "10.0.2.15/24", Gateway: "10.0.2.2"}})
	if err != nil || gw.String() != "10.0.2.2" || guest.String() != "10.0.2.15" {
		t.Errorf("%s %s %v", gw, guest, err)
	}
	if _, _, err := hostNetAddrs(nil); err == nil {
		t.Error("no network")
	}
	if _, _, err := hostNetAddrs([]guestspec.Network{{Address6: "fd00::2/64", Gateway6: "fd00::1"}}); err == nil {
		t.Error("IPv6 alone")
	}
}
