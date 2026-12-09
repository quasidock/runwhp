//go:build !windows

package netstack

import "net/netip"

// hostLoopback is 127.0.0.1 where runwhp cannot list the host's listeners.
func hostLoopback(udp bool, port uint16) netip.Addr {
	return netip.AddrFrom4([4]byte{127, 0, 0, 1})
}
