//go:build linux

package main

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"golang.org/x/sys/unix"
)

// Each change to a default route is one rtnetlink request of the right
// kind, flags and family; a delete names no gateway, so that it takes
// whichever default route of the family there is.
func TestRouteMessage(t *testing.T) {
	ne := binary.NativeEndian
	for _, gw := range []netip.Addr{netip.MustParseAddr("172.18.0.1"), netip.MustParseAddr("fd2b:e712:a82f::1")} {
		family, size := byte(unix.AF_INET), 44
		if gw.Is6() {
			family, size = unix.AF_INET6, 56
		}
		tests := []struct {
			op           routeOp
			length       int
			kind, flags  uint16
			protocol, sc byte
		}{
			{routeAdd, size, unix.RTM_NEWROUTE, unix.NLM_F_REQUEST | unix.NLM_F_ACK | unix.NLM_F_CREATE | unix.NLM_F_EXCL, unix.RTPROT_BOOT, unix.RT_SCOPE_UNIVERSE},
			{routeReplace, size, unix.RTM_NEWROUTE, unix.NLM_F_REQUEST | unix.NLM_F_ACK | unix.NLM_F_CREATE | unix.NLM_F_REPLACE, unix.RTPROT_BOOT, unix.RT_SCOPE_UNIVERSE},
			{routeDelete, 28, unix.RTM_DELROUTE, unix.NLM_F_REQUEST | unix.NLM_F_ACK, 0, unix.RT_SCOPE_NOWHERE},
		}
		for _, tt := range tests {
			b := routeMessage(tt.op, gw, 3)
			if len(b) != tt.length || int(ne.Uint32(b)) != tt.length {
				t.Errorf("%s op %d: %d bytes, header says %d, want %d", gw, tt.op, len(b), ne.Uint32(b), tt.length)
				continue
			}
			if kind, flags := ne.Uint16(b[4:]), ne.Uint16(b[6:]); kind != tt.kind || flags != tt.flags {
				t.Errorf("%s op %d: type %d flags %#x, want %d %#x", gw, tt.op, kind, flags, tt.kind, tt.flags)
			}
			if rtm := b[16:]; rtm[0] != family || rtm[1] != 0 || rtm[4] != unix.RT_TABLE_MAIN || rtm[5] != tt.protocol || rtm[6] != tt.sc {
				t.Errorf("%s op %d: rtmsg % x", gw, tt.op, rtm[:8])
			}
			if tt.op != routeDelete {
				n := len(gw.AsSlice())
				if got, ok := netip.AddrFromSlice(b[32 : 32+n]); !ok || got != gw || ne.Uint16(b[28:]) != uint16(4+n) || ne.Uint16(b[30:]) != unix.RTA_GATEWAY {
					t.Errorf("%s op %d: gateway % x", gw, tt.op, b[28:32+n])
				}
				if oif := b[32+n:]; ne.Uint16(oif[2:]) != unix.RTA_OIF || ne.Uint32(oif[4:]) != 3 {
					t.Errorf("%s op %d: oif % x", gw, tt.op, oif)
				}
			}
		}
	}
}

// An IPv6 address is one RTM_NEWADDR request, without duplicate address
// detection.
func TestAddressMessage(t *testing.T) {
	ne := binary.NativeEndian
	p := netip.MustParsePrefix("fd2b:e712:a82f::2/64")
	b := addressMessage(p, 4)
	if len(b) != 64 || ne.Uint32(b) != 64 || ne.Uint16(b[4:]) != unix.RTM_NEWADDR ||
		ne.Uint16(b[6:]) != unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL {
		t.Fatalf("header % x", b[:16])
	}
	if ifa := b[16:24]; ifa[0] != unix.AF_INET6 || ifa[1] != 64 || ifa[2] != unix.IFA_F_NODAD || ifa[3] != unix.RT_SCOPE_UNIVERSE || ne.Uint32(ifa[4:]) != 4 {
		t.Errorf("ifaddrmsg % x", ifa)
	}
	for i, typ := range []uint16{unix.IFA_LOCAL, unix.IFA_ADDRESS} {
		attr := b[24+20*i:]
		if ne.Uint16(attr) != 20 || ne.Uint16(attr[2:]) != typ || netip.AddrFrom16([16]byte(attr[4:20])) != p.Addr() {
			t.Errorf("attribute %d % x", i, attr[:20])
		}
	}
}
