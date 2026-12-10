//go:build linux

package main

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

// Each change to the default route is one rtnetlink request of the right
// kind and flags; a delete names no gateway, so that it takes whichever
// default route there is.
func TestRouteMessage(t *testing.T) {
	ne := binary.NativeEndian
	gw := [4]byte{172, 18, 0, 1}
	tests := []struct {
		op           routeOp
		length       int
		kind, flags  uint16
		protocol, sc byte
	}{
		{routeAdd, 44, unix.RTM_NEWROUTE, unix.NLM_F_REQUEST | unix.NLM_F_ACK | unix.NLM_F_CREATE | unix.NLM_F_EXCL, unix.RTPROT_BOOT, unix.RT_SCOPE_UNIVERSE},
		{routeReplace, 44, unix.RTM_NEWROUTE, unix.NLM_F_REQUEST | unix.NLM_F_ACK | unix.NLM_F_CREATE | unix.NLM_F_REPLACE, unix.RTPROT_BOOT, unix.RT_SCOPE_UNIVERSE},
		{routeDelete, 28, unix.RTM_DELROUTE, unix.NLM_F_REQUEST | unix.NLM_F_ACK, 0, unix.RT_SCOPE_NOWHERE},
	}
	for _, tt := range tests {
		b := routeMessage(tt.op, gw, 3)
		if len(b) != tt.length || int(ne.Uint32(b)) != tt.length {
			t.Errorf("op %d: %d bytes, header says %d, want %d", tt.op, len(b), ne.Uint32(b), tt.length)
			continue
		}
		if kind, flags := ne.Uint16(b[4:]), ne.Uint16(b[6:]); kind != tt.kind || flags != tt.flags {
			t.Errorf("op %d: type %d flags %#x, want %d %#x", tt.op, kind, flags, tt.kind, tt.flags)
		}
		if rtm := b[16:]; rtm[0] != unix.AF_INET || rtm[1] != 0 || rtm[4] != unix.RT_TABLE_MAIN || rtm[5] != tt.protocol || rtm[6] != tt.sc {
			t.Errorf("op %d: rtmsg % x", tt.op, rtm[:8])
		}
		if tt.op != routeDelete {
			if got := [4]byte(b[32:36]); got != gw || ne.Uint16(b[30:]) != unix.RTA_GATEWAY {
				t.Errorf("op %d: gateway % x", tt.op, b[28:36])
			}
			if ne.Uint16(b[38:]) != unix.RTA_OIF || ne.Uint32(b[40:]) != 3 {
				t.Errorf("op %d: oif % x", tt.op, b[36:44])
			}
		}
	}
}
