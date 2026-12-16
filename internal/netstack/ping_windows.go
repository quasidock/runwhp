package netstack

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The ICMP helper API sends echo requests without the raw socket that only
// an administrator may open.
var (
	iphlpapi        = windows.NewLazySystemDLL("iphlpapi.dll")
	icmpCreateFile  = iphlpapi.NewProc("IcmpCreateFile")
	icmpSendEcho2   = iphlpapi.NewProc("IcmpSendEcho2")
	icmp6CreateFile = iphlpapi.NewProc("Icmp6CreateFile")
	icmp6SendEcho2  = iphlpapi.NewProc("Icmp6SendEcho2")
)

// ipOptionInformation is IP_OPTION_INFORMATION, for 64-bit Windows.
type ipOptionInformation struct {
	TTL         uint8
	TOS         uint8
	Flags       uint8
	OptionsSize uint8
	OptionsData uintptr
}

// icmpEchoReply is ICMP_ECHO_REPLY, for 64-bit Windows.
type icmpEchoReply struct {
	Address       [4]byte
	Status        uint32
	RoundTripTime uint32
	DataSize      uint16
	Reserved      uint16
	Data          uintptr
	Options       ipOptionInformation
}

// icmpv6EchoReply is ICMPV6_ECHO_REPLY: an IPV6_ADDRESS_EX, packed to 26
// bytes (port, flow information, address, scope), then the status, aligned.
type icmpv6EchoReply struct {
	Port          uint16
	FlowInfo      [4]byte
	Address       [16]byte
	ScopeID       [4]byte
	_             [2]byte
	Status        uint32
	RoundTripTime uint32
}

const (
	ipFlagDF            = 0x02
	ipSuccess           = 0
	ipDestNetUnreach    = 11002 // IP_DEST_NO_ROUTE for IPv6
	ipDestHostUnreach   = 11003
	ipReqTimedOut       = 11010
	ipTTLExpiredTransit = 11013
)

var (
	icmpOnce   sync.Once
	icmpHandle windows.Handle
	icmpErr    error

	icmp6Once   sync.Once
	icmp6Handle windows.Handle
	icmp6Err    error
)

// systemPinger sends echo requests through IcmpSendEcho2, and IPv6 ones
// through Icmp6SendEcho2, unelevated. One handle for each family serves
// every request at once, each call blocking a thread until its reply or
// its timeout.
func systemPinger() Pinger {
	return func(ctx context.Context, e Echo) (EchoReply, error) {
		if e.Dst.Is6() && !e.Dst.Is4In6() {
			return ping6(ctx, e)
		}
		e.Dst = e.Dst.Unmap()
		icmpOnce.Do(func() {
			h, _, err := icmpCreateFile.Call()
			if windows.Handle(h) == windows.InvalidHandle {
				icmpErr = fmt.Errorf("IcmpCreateFile: %w", err)
				return
			}
			icmpHandle = windows.Handle(h)
		})
		if icmpErr != nil {
			return EchoReply{}, icmpErr
		}
		opts := ipOptionInformation{TTL: e.TTL}
		if e.DF {
			opts.Flags = ipFlagDF
		}
		timeout := echoTimeout(ctx, e)
		if timeout <= 0 {
			return EchoReply{}, ErrNoReply
		}
		// Room for the reply, its data, an ICMP error's 8 bytes, and the
		// IO_STATUS_BLOCK the call may write.
		buf := make([]byte, int(unsafe.Sizeof(icmpEchoReply{}))+len(e.Data)+8+16)
		var data uintptr
		if len(e.Data) > 0 {
			data = uintptr(unsafe.Pointer(&e.Data[0]))
		}
		dst := e.Dst.As4()
		n, _, err := icmpSendEcho2.Call(uintptr(icmpHandle), 0, 0, 0,
			uintptr(binary.LittleEndian.Uint32(dst[:])), // IPAddr: the address's bytes in memory order
			data, uintptr(len(e.Data)), uintptr(unsafe.Pointer(&opts)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(timeout.Milliseconds()))
		if n == 0 {
			if errno, ok := err.(windows.Errno); ok && errno == ipReqTimedOut {
				return EchoReply{}, ErrNoReply
			}
			return EchoReply{}, fmt.Errorf("IcmpSendEcho2: %w", err)
		}
		r := (*icmpEchoReply)(unsafe.Pointer(&buf[0]))
		reply := EchoReply{From: netip.AddrFrom4(r.Address), TTL: r.Options.TTL}
		switch r.Status {
		case ipSuccess:
			return reply, nil
		case ipTTLExpiredTransit:
			reply.TTLExpired = true
			return reply, nil
		case ipReqTimedOut:
			return EchoReply{}, ErrNoReply
		}
		return EchoReply{}, fmt.Errorf("%s: IP status %d", e.Dst, r.Status)
	}
}

// echoTimeout is how long e may wait for its reply, within ctx.
func echoTimeout(ctx context.Context, e Echo) time.Duration {
	timeout := e.Timeout
	if d, ok := ctx.Deadline(); ok {
		if left := time.Until(d); left < timeout {
			timeout = left
		}
	}
	return timeout
}

// ping6 is systemPinger for an IPv6 address, through Icmp6SendEcho2 from
// whichever source address the host picks. IPv6 has no don't-fragment
// flag, and the reply says nothing of its hop limit.
func ping6(ctx context.Context, e Echo) (EchoReply, error) {
	icmp6Once.Do(func() {
		h, _, err := icmp6CreateFile.Call()
		if windows.Handle(h) == windows.InvalidHandle {
			icmp6Err = fmt.Errorf("Icmp6CreateFile: %w", err)
			return
		}
		icmp6Handle = windows.Handle(h)
	})
	if icmp6Err != nil {
		return EchoReply{}, icmp6Err
	}
	timeout := echoTimeout(ctx, e)
	if timeout <= 0 {
		return EchoReply{}, ErrNoReply
	}
	src := windows.RawSockaddrInet6{Family: windows.AF_INET6}
	dst := windows.RawSockaddrInet6{Family: windows.AF_INET6, Addr: e.Dst.As16()}
	opts := ipOptionInformation{TTL: e.TTL}
	buf := make([]byte, int(unsafe.Sizeof(icmpv6EchoReply{}))+len(e.Data)+8+16)
	var data uintptr
	if len(e.Data) > 0 {
		data = uintptr(unsafe.Pointer(&e.Data[0]))
	}
	n, _, err := icmp6SendEcho2.Call(uintptr(icmp6Handle), 0, 0, 0,
		uintptr(unsafe.Pointer(&src)), uintptr(unsafe.Pointer(&dst)),
		data, uintptr(len(e.Data)), uintptr(unsafe.Pointer(&opts)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(timeout.Milliseconds()))
	if n == 0 {
		switch err {
		case windows.Errno(ipReqTimedOut):
			return EchoReply{}, ErrNoReply
		case windows.ERROR_NETWORK_UNREACHABLE, windows.ERROR_HOST_UNREACHABLE:
			return EchoReply{}, fmt.Errorf("%s: %w", e.Dst, ErrUnreachable)
		}
		return EchoReply{}, fmt.Errorf("Icmp6SendEcho2: %w", err)
	}
	r := (*icmpv6EchoReply)(unsafe.Pointer(&buf[0]))
	reply := EchoReply{From: netip.AddrFrom16(r.Address)}
	switch r.Status {
	case ipSuccess:
		return reply, nil
	case ipTTLExpiredTransit: // IP_HOP_LIMIT_EXCEEDED
		reply.TTLExpired = true
		return reply, nil
	case ipReqTimedOut:
		return EchoReply{}, ErrNoReply
	case ipDestNetUnreach, ipDestHostUnreach:
		return EchoReply{}, fmt.Errorf("%s: %w", e.Dst, ErrUnreachable)
	}
	return EchoReply{}, fmt.Errorf("%s: IP status %d", e.Dst, r.Status)
}
