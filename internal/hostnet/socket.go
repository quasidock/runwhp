package hostnet

import (
	"encoding/binary"
	"net/netip"
)

// Socket is a socket the container listens on: a TCP socket's listen, or a
// UDP socket bound to a port outside the ephemeral range.
type Socket struct {
	Proto string // "tcp" or "udp"
	Port  uint16
	// Addr is the address it is bound to: unspecified for every address.
	Addr netip.Addr
}

// parseSocketValue reads a Sockets value: protocol, family, port in host
// byte order, and the address bound.
func parseSocketValue(v []byte) (Socket, bool) {
	s := Socket{Port: binary.NativeEndian.Uint16(v[2:])}
	switch v[0] {
	case ipprotoTCP:
		s.Proto = "tcp"
	case ipprotoUDP:
		s.Proto = "udp"
	default:
		return s, false
	}
	switch v[1] {
	case afInet:
		s.Addr = netip.AddrFrom4([4]byte(v[4:8]))
	case afInet6:
		s.Addr = netip.AddrFrom16([16]byte(v[4:20]))
	default:
		return s, false
	}
	return s, true
}
