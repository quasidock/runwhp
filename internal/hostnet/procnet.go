package hostnet

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
)

// Socket states, as /proc/net/tcp and udp give them.
const (
	tcpListen = 0x0a
	udpClose  = 0x07 // bound, not connected
)

// ParseProcNet reads the sockets one of /proc/net/tcp, tcp6, udp or udp6
// lists, for proto, "tcp" or "udp": those listening, for TCP, and for UDP
// those bound, not connected, to a port outside low to high, the range
// Linux gives a socket bound to port 0, as the programs keep them.
func ParseProcNet(proto string, data []byte, low, high uint16) []Socket {
	var out []Socket
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Scan() // the heading
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 {
			continue
		}
		state, err := strconv.ParseUint(f[3], 16, 8)
		if err != nil {
			continue
		}
		hexAddr, hexPort, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(hexPort, 16, 16)
		if err != nil {
			continue
		}
		raw, err := hex.DecodeString(hexAddr)
		if err != nil || len(raw) != 4 && len(raw) != 16 {
			continue
		}
		// Each 32-bit word is printed as a number in host byte order: the
		// address's bytes are each word's, reversed on a little-endian
		// host.
		for i := 0; i < len(raw); i += 4 {
			binary.BigEndian.PutUint32(raw[i:], binary.NativeEndian.Uint32(raw[i:]))
		}
		var addr netip.Addr
		if len(raw) == 4 {
			addr = netip.AddrFrom4([4]byte(raw))
		} else {
			addr = netip.AddrFrom16([16]byte(raw))
		}
		p := uint16(port)
		switch {
		case proto == "tcp" && state == tcpListen:
		case proto == "udp" && state == udpClose && p != 0 && (p < low || p > high):
		default:
			continue
		}
		out = append(out, Socket{Proto: proto, Port: p, Addr: addr})
	}
	return out
}
