package netstack

import (
	"encoding/binary"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

// iphlpapi, as ping_windows.go loads it, lists the host's sockets.
var (
	getExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
	getExtendedUdpTable = iphlpapi.NewProc("GetExtendedUdpTable")
)

const (
	tcpTableOwnerPIDListener = 3 // TCP_TABLE_OWNER_PID_LISTENER
	udpTableOwnerPID         = 1 // UDP_TABLE_OWNER_PID
)

// hostLoopback is the address of the host's loopback a connection to the
// gateway on port reaches: 127.0.0.1, unless only ::1 or :: listens there,
// as a server bound to localhost by Node 17 or later does, which resolves
// it to ::1. Windows lists its listeners in about 25 us.
func hostLoopback(udp bool, port uint16) netip.Addr {
	v4 := netip.AddrFrom4([4]byte{127, 0, 0, 1})
	if l, err := listening(udp, windows.AF_INET, port); err != nil || l[v4] || l[netip.IPv4Unspecified()] {
		return v4
	}
	if l, err := listening(udp, windows.AF_INET6, port); err == nil && (l[netip.IPv6Loopback()] || l[netip.IPv6Unspecified()]) {
		return netip.IPv6Loopback()
	}
	return v4
}

// listening are the local addresses of the host's TCP listeners, or UDP
// sockets, of family af on port.
func listening(udp bool, af uint32, port uint16) (map[netip.Addr]bool, error) {
	proc, class := getExtendedTcpTable, uintptr(tcpTableOwnerPIDListener)
	// Each row's local address and port, as MIB_TCPROW_OWNER_PID,
	// MIB_TCP6ROW_OWNER_PID, MIB_UDPROW_OWNER_PID and MIB_UDP6ROW_OWNER_PID
	// lay them out.
	rowSize, addrAt, portAt := 24, 4, 8
	if af == windows.AF_INET6 {
		rowSize, addrAt, portAt = 56, 0, 20
	}
	if udp {
		proc, class = getExtendedUdpTable, udpTableOwnerPID
		rowSize, addrAt, portAt = 12, 0, 4
		if af == windows.AF_INET6 {
			rowSize, addrAt, portAt = 28, 0, 20
		}
	}
	buf := make([]byte, 16<<10)
	for {
		size := uint32(len(buf))
		r, _, _ := proc.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, uintptr(af), class, 0)
		if r == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) && int(size) > len(buf) {
			buf = make([]byte, size+4096)
			continue
		}
		if r != 0 {
			return nil, windows.Errno(r)
		}
		break
	}
	n := int(binary.LittleEndian.Uint32(buf))
	l := map[netip.Addr]bool{}
	for i := 0; i < n; i++ {
		row := buf[4+i*rowSize:]
		if len(row) < rowSize {
			break
		}
		// The port is in network order in the low half of a DWORD.
		if binary.BigEndian.Uint16(row[portAt:]) != port {
			continue
		}
		var a netip.Addr
		if af == windows.AF_INET6 {
			a = netip.AddrFrom16([16]byte(row[addrAt : addrAt+16]))
		} else {
			a = netip.AddrFrom4([4]byte(row[addrAt : addrAt+4]))
		}
		l[a] = true
	}
	return l, nil
}
