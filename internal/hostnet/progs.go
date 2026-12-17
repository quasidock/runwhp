package hostnet

import (
	"encoding/binary"
	"net/netip"
)

// Program types and attach types, by the kernel's numbers (enum
// bpf_prog_type, enum bpf_attach_type).
const (
	progCgroupSock     = 9
	progSockOps        = 13
	progCgroupSockAddr = 18

	attachSockOps       = 3
	attachInet4Bind     = 8
	attachInet6Bind     = 9
	attachInet4Connect  = 10
	attachInet6Connect  = 11
	attachInet4PostBind = 12
	attachInet6PostBind = 13
	attachUDP4Sendmsg   = 14
	attachUDP4Recvmsg   = 19
	attachUDP6Recvmsg   = 20
	attachInet4Peer     = 29 // BPF_CGROUP_INET4_GETPEERNAME
	attachInet6Peer     = 30 // BPF_CGROUP_INET6_GETPEERNAME
	attachSockRelease   = 34
)

// Context offsets: struct bpf_sock_ops, struct bpf_sock and struct
// bpf_sock_addr in include/uapi/linux/bpf.h.
const (
	opsOp        = 0
	opsFamily    = 20
	opsLocalIP4  = 28
	opsLocalIP6  = 48
	opsLocalPort = 68 // host byte order

	sockFamily   = 4
	sockProtocol = 12
	sockSrcIP4   = 24
	sockSrcIP6   = 28
	sockSrcPort  = 44 // host byte order

	addrUserIP4  = 4
	addrUserIP6  = 8
	addrUserPort = 24 // network byte order
	addrType     = 32
)

const (
	opTCPListen = 11 // BPF_SOCK_OPS_TCP_LISTEN_CB

	afInet  = 2
	afInet6 = 10

	ipprotoTCP = 6
	ipprotoUDP = 17

	sockDgram = 2

	// currentNetns, as a lookup's netns argument, is the program's own.
	currentNetns = -1
)

// The listening sockets map: its key is a socket's cookie, its value a
// socketValue.
const (
	socketKeySize   = 8
	socketValueSize = 24
	// The redirected sockets map: a socket's cookie, and the address the
	// program asked for, 16 bytes, an IPv4 one mapped into IPv6.
	redirKeySize   = 8
	redirValueSize = 16
	// The map of UDP sockets bound to port 0: a socket's cookie, and a
	// word that says nothing.
	autoKeySize   = 8
	autoValueSize = 4
)

// Maps are the maps the programs share, by file descriptor.
type Maps struct {
	// Sockets has an entry for each listening TCP socket and each UDP
	// socket bound to a port of its choosing.
	Sockets int
	// Redirected has an entry for each socket sent to the host, with the
	// address it asked for.
	Redirected int
	// Ring wakes the reader as Sockets changes.
	Ring int
	// Auto has an entry for each UDP socket whose bind asked for port 0,
	// any port: the port its bind ends with is a client's.
	Auto int
}

// Params are what the programs are built with.
type Params struct {
	// Gateway is the address loopback traffic with no listener in the
	// guest is sent to instead: the default link's gateway, which the
	// host's network stack takes to the host's loopback.
	Gateway netip.Addr
}

// Program is a program, ready to load and attach to a cgroup.
type Program struct {
	Name string
	// Type is the program's type, ExpectedAttach the attach type its load
	// names, and Attach the one it is attached with.
	Type, ExpectedAttach, Attach uint32
	Code                         []byte
}

// Programs are the programs a guest needs: with track, those that keep
// Maps.Sockets, a TCP socket's listen and a UDP socket's bind, before
// it, to tell port 0 from the others, and after it; with
// redirect, those that send loopback traffic with no listener in the guest
// to the gateway, and show the program the address it asked for again,
// connect and sendmsg rewriting it, getpeername and recvmsg restoring it
// (but not an IPv6 socket's sendmsg: the kernel refuses an IPv4-mapped
// address there, with ENOTSUPP, so UDP to ::1 stays in the guest);
// and either way, a socket's release, which forgets it from the maps.
func Programs(m Maps, p Params, track, redirect bool) ([]Program, error) {
	gw := gatewayWord(p.Gateway)
	specs := []spec{{"rw_release", progCgroupSock, attachSockRelease, attachSockRelease, func(a *asm) { releaseProg(a, m) }}}
	if track {
		specs = append(specs,
			spec{"rw_listen", progSockOps, 0, attachSockOps, func(a *asm) { listenProg(a, m) }},
			spec{"rw_prebind4", progCgroupSockAddr, attachInet4Bind, attachInet4Bind, func(a *asm) { preBindProg(a, m) }},
			spec{"rw_prebind6", progCgroupSockAddr, attachInet6Bind, attachInet6Bind, func(a *asm) { preBindProg(a, m) }},
			spec{"rw_bind4", progCgroupSock, attachInet4PostBind, attachInet4PostBind, func(a *asm) { bindProg(a, m, false) }},
			spec{"rw_bind6", progCgroupSock, attachInet6PostBind, attachInet6PostBind, func(a *asm) { bindProg(a, m, true) }})
	}
	if redirect {
		specs = append(specs,
			spec{"rw_connect4", progCgroupSockAddr, attachInet4Connect, attachInet4Connect, func(a *asm) { redirect4Prog(a, m, gw) }},
			spec{"rw_sendmsg4", progCgroupSockAddr, attachUDP4Sendmsg, attachUDP4Sendmsg, func(a *asm) { redirect4Prog(a, m, gw) }},
			spec{"rw_connect6", progCgroupSockAddr, attachInet6Connect, attachInet6Connect, func(a *asm) { redirect6Prog(a, m, gw) }},
			spec{"rw_recvmsg4", progCgroupSockAddr, attachUDP4Recvmsg, attachUDP4Recvmsg, func(a *asm) { restore4Prog(a, m, gw) }},
			spec{"rw_peer4", progCgroupSockAddr, attachInet4Peer, attachInet4Peer, func(a *asm) { restore4Prog(a, m, gw) }},
			spec{"rw_recvmsg6", progCgroupSockAddr, attachUDP6Recvmsg, attachUDP6Recvmsg, func(a *asm) { restore6Prog(a, m, gw) }},
			spec{"rw_peer6", progCgroupSockAddr, attachInet6Peer, attachInet6Peer, func(a *asm) { restore6Prog(a, m, gw) }})
	}
	return build(specs)
}

type spec struct {
	name                  string
	typ, expected, attach uint32
	gen                   func(*asm)
}

func build(specs []spec) ([]Program, error) {
	var ps []Program
	for _, s := range specs {
		a := newAsm()
		s.gen(a)
		code, err := a.bytes()
		if err != nil {
			return nil, err
		}
		ps = append(ps, Program{Name: s.name, Type: s.typ, ExpectedAttach: s.expected, Attach: s.attach, Code: code})
	}
	return ps, nil
}

// gatewayWord is the gateway's address as a 32-bit word read from memory
// in network byte order, as the context's user_ip4 holds it.
func gatewayWord(a netip.Addr) uint32 {
	b := a.Unmap().As4()
	return binary.LittleEndian.Uint32(b[:])
}

// The stack of the tracking programs: the socket's value at -24, its key,
// the cookie, at -32.
const (
	valueAt = -24
	keyAt   = -32
)

// track records the socket in r6's context, whose value is on the stack,
// under its cookie, and wakes the reader.
func track(a *asm, m Maps) {
	a.movReg(r1, r6)
	a.call(fnGetSocketCookie)
	a.stx(sizeDW, r10, keyAt, r0)
	a.ldMap(r1, m.Sockets)
	a.stackPtr(r2, keyAt)
	a.stackPtr(r3, valueAt)
	a.mov64(r4, 0)
	a.call(fnMapUpdateElem)
	notify(a, m, keyAt)
}

// notify writes the 8 bytes at off to the ring, which wakes its reader.
func notify(a *asm, m Maps, off int16) {
	a.ldMap(r1, m.Ring)
	a.stackPtr(r2, off)
	a.mov64(r3, 8)
	a.mov64(r4, 0)
	a.call(fnRingbufOutput)
}

// listenProg is a sock_ops program: at a TCP socket's listen, it records
// the socket, with its family, port and address.
func listenProg(a *asm, m Maps) {
	a.movReg(r6, r1)
	a.ldx(sizeW, r2, r6, opsOp)
	a.jmp32(jmpJNE, r2, opTCPListen, "out")
	a.zero(valueAt, 24)
	a.st(sizeB, r10, valueAt, ipprotoTCP)
	a.ldx(sizeW, r2, r6, opsFamily)
	a.stx(sizeB, r10, valueAt+1, r2)
	a.ldx(sizeW, r3, r6, opsLocalPort)
	a.stx(sizeH, r10, valueAt+2, r3)
	a.jmp32(jmpJNE, r2, afInet6, "v4")
	for i := int16(0); i < 16; i += 4 {
		a.ldx(sizeW, r3, r6, opsLocalIP6+i)
		a.stx(sizeW, r10, valueAt+4+i, r3)
	}
	a.ja("track")
	a.label("v4")
	a.ldx(sizeW, r3, r6, opsLocalIP4)
	a.stx(sizeW, r10, valueAt+4, r3)
	a.label("track")
	track(a, m)
	a.label("out")
	a.returnOne()
}

// preBindProg is a bind program, run before the bind: a UDP socket whose
// bind asks for port 0 is marked in Maps.Auto, and one that asks for
// another port unmarked, in case an earlier bind failed.
func preBindProg(a *asm, m Maps) {
	const key, value = -8, -16
	a.movReg(r6, r1)
	a.ldx(sizeW, r2, r6, addrType)
	a.jmp32(jmpJNE, r2, sockDgram, "out")
	a.movReg(r1, r6)
	a.call(fnGetSocketCookie)
	a.stx(sizeDW, r10, key, r0)
	a.ldx(sizeW, r3, r6, addrUserPort)
	a.jmp32(jmpJNE, r3, 0, "fixed")
	a.zero(value, 8)
	a.ldMap(r1, m.Auto)
	a.stackPtr(r2, key)
	a.stackPtr(r3, value)
	a.mov64(r4, 0)
	a.call(fnMapUpdateElem)
	a.ja("out")
	a.label("fixed")
	a.ldMap(r1, m.Auto)
	a.stackPtr(r2, key)
	a.call(fnMapDeleteElem)
	a.label("out")
	a.returnOne()
}

// bindProg is a post-bind program: a UDP socket bound to a port of its
// choosing, not marked in Maps.Auto, is recorded, with its port and
// address; a marked one is unmarked.
func bindProg(a *asm, m Maps, v6 bool) {
	a.movReg(r6, r1)
	a.ldx(sizeW, r2, r6, sockProtocol)
	a.jmp32(jmpJNE, r2, ipprotoUDP, "out")
	a.movReg(r1, r6)
	a.call(fnGetSocketCookie)
	a.stx(sizeDW, r10, keyAt, r0)
	a.ldMap(r1, m.Auto)
	a.stackPtr(r2, keyAt)
	a.call(fnMapLookupElem)
	a.jmp64(jmpJEQ, r0, 0, "keep")
	a.ldMap(r1, m.Auto)
	a.stackPtr(r2, keyAt)
	a.call(fnMapDeleteElem)
	a.ja("out")
	a.label("keep")
	a.ldx(sizeW, r3, r6, sockSrcPort)
	a.zero(valueAt, 24)
	a.st(sizeB, r10, valueAt, ipprotoUDP)
	if v6 {
		a.st(sizeB, r10, valueAt+1, afInet6)
	} else {
		a.st(sizeB, r10, valueAt+1, afInet)
	}
	a.stx(sizeH, r10, valueAt+2, r3)
	if v6 {
		for i := int16(0); i < 16; i += 4 {
			a.ldx(sizeW, r2, r6, sockSrcIP6+i)
			a.stx(sizeW, r10, valueAt+4+i, r2)
		}
	} else {
		a.ldx(sizeW, r2, r6, sockSrcIP4)
		a.stx(sizeW, r10, valueAt+4, r2)
	}
	track(a, m)
	a.label("out")
	a.returnOne()
}

// releaseProg is a socket release program: a recorded socket is
// forgotten, and the reader woken; a redirected one forgotten.
func releaseProg(a *asm, m Maps) {
	const key = -8
	a.movReg(r6, r1)
	a.call(fnGetSocketCookie)
	a.stx(sizeDW, r10, key, r0)
	a.ldMap(r1, m.Sockets)
	a.stackPtr(r2, key)
	a.call(fnMapLookupElem)
	a.jmp64(jmpJEQ, r0, 0, "redir")
	a.ldMap(r1, m.Sockets)
	a.stackPtr(r2, key)
	a.call(fnMapDeleteElem)
	notify(a, m, key)
	a.label("redir")
	a.ldMap(r1, m.Redirected)
	a.stackPtr(r2, key)
	a.call(fnMapDeleteElem)
	a.ldMap(r1, m.Auto)
	a.stackPtr(r2, key)
	a.call(fnMapDeleteElem)
	a.returnOne()
}

// lookup looks for a guest socket matching the tuple of size bytes at off,
// TCP or UDP as the context's socket is, and jumps to found with it in r0,
// or to miss. The socket found must be released.
func lookup(a *asm, off int16, size int32, found, miss string) {
	a.ldx(sizeW, r7, r6, addrType)
	a.movReg(r1, r6)
	a.stackPtr(r2, off)
	a.mov64(r3, size)
	a.mov64(r4, currentNetns)
	a.mov64(r5, 0)
	a.jmp32(jmpJEQ, r7, sockDgram, found+"_udp")
	a.call(fnSkLookupTCP)
	a.ja(found + "_check")
	a.label(found + "_udp")
	a.call(fnSkLookupUDP)
	a.label(found + "_check")
	a.jmp64(jmpJEQ, r0, 0, miss)
	a.label(found)
	a.movReg(r1, r0)
	a.call(fnSkRelease)
}

// remember records the address the context's socket asked for, 16 bytes
// of user_ip6 or 4 of user_ip4, under its cookie.
func remember(a *asm, m Maps, v6 bool) {
	const key, value = -64, -56
	a.movReg(r1, r6)
	a.call(fnGetSocketCookie)
	a.stx(sizeDW, r10, key, r0)
	a.zero(value, 16)
	if v6 {
		for i := int16(0); i < 16; i += 4 {
			a.ldx(sizeW, r2, r6, addrUserIP6+i)
			a.stx(sizeW, r10, value+i, r2)
		}
	} else {
		// IPv4-mapped, so that an IPv6 socket's recvmsg, which an IPv4
		// destination of its sendmsg leads through the IPv4 hook, restores
		// it as one.
		a.mov32(r2, mappedWord)
		a.stx(sizeW, r10, value+8, r2)
		a.ldx(sizeW, r2, r6, addrUserIP4)
		a.stx(sizeW, r10, value+12, r2)
	}
	a.ldMap(r1, m.Redirected)
	a.stackPtr(r2, key)
	a.stackPtr(r3, value)
	a.mov64(r4, 0)
	a.call(fnMapUpdateElem)
}

// v4Tuple writes an IPv4 lookup tuple at -16: no source, and the
// context's user_ip4, or the last word of user_ip6, and port.
func v4Tuple(a *asm, addrOff int16) {
	a.zero(-16, 16)
	a.ldx(sizeW, r2, r6, addrOff)
	a.stx(sizeW, r10, -12, r2)
	a.ldx(sizeW, r2, r6, addrUserPort)
	a.stx(sizeH, r10, -6, r2)
}

// redirect4Prog, for connect and sendmsg on an IPv4 socket: an address in
// 127.0.0.0/8 that no guest socket answers on the port becomes the
// gateway's.
func redirect4Prog(a *asm, m Maps, gw uint32) {
	a.movReg(r6, r1)
	a.ldx(sizeB, r2, r6, addrUserIP4)
	a.jmp32(jmpJNE, r2, 127, "out")
	v4Tuple(a, addrUserIP4)
	lookup(a, -16, 12, "local", "redirect")
	a.ja("out")
	a.label("redirect")
	remember(a, m, false)
	a.mov32(r2, gw)
	a.stx(sizeW, r6, addrUserIP4, r2)
	a.label("out")
	a.returnOne()
}

// IPv6 words as read from memory: ::ffff:0:0/96's third, and ::1's last.
const (
	mappedWord   = 0xffff0000
	loopbackWord = 0x01000000
)

// redirect6Prog, for connect and sendmsg on an IPv6 socket: ::1, or an
// IPv4-mapped address in 127.0.0.0/8, that no guest socket answers on the
// port becomes the gateway's, IPv4-mapped.
func redirect6Prog(a *asm, m Maps, gw uint32) {
	a.movReg(r6, r1)
	a.ldx(sizeW, r2, r6, addrUserIP6)
	a.jmp32(jmpJNE, r2, 0, "out")
	a.ldx(sizeW, r2, r6, addrUserIP6+4)
	a.jmp32(jmpJNE, r2, 0, "out")
	a.ldx(sizeW, r2, r6, addrUserIP6+8)
	a.jmp32(jmpJEQ, r2, 0, "v6")
	a.jmp32(jmpJNE, r2, mappedWord, "out")
	// IPv4-mapped: the guest's IPv4 sockets answer it.
	a.ldx(sizeB, r2, r6, addrUserIP6+12)
	a.jmp32(jmpJNE, r2, 127, "out")
	v4Tuple(a, addrUserIP6+12)
	lookup(a, -16, 12, "local4", "redirect")
	a.ja("out")

	a.label("v6")
	a.ldx(sizeW, r2, r6, addrUserIP6+12)
	a.jmp32(jmpJNE, r2, loopbackWord, "out")
	// struct bpf_sock_tuple's ipv6: saddr at -40, daddr at -24, the
	// ports at -8 and -6.
	a.zero(-40, 40)
	a.mov32(r2, loopbackWord)
	a.stx(sizeW, r10, -12, r2)
	a.ldx(sizeW, r2, r6, addrUserPort)
	a.stx(sizeH, r10, -6, r2)
	lookup(a, -40, 36, "local6", "redirect")
	a.ja("out")

	a.label("redirect")
	remember(a, m, true)
	a.mov32(r2, mappedWord)
	a.stx(sizeW, r6, addrUserIP6+8, r2)
	a.mov32(r2, gw)
	a.stx(sizeW, r6, addrUserIP6+12, r2)
	a.label("out")
	a.returnOne()
}

// redirected looks the context's socket up among those redirected, and
// jumps to out if it is not; r0 is its value otherwise.
func redirected(a *asm, m Maps) {
	const key = -8
	a.movReg(r1, r6)
	a.call(fnGetSocketCookie)
	a.stx(sizeDW, r10, key, r0)
	a.ldMap(r1, m.Redirected)
	a.stackPtr(r2, key)
	a.call(fnMapLookupElem)
	a.jmp64(jmpJEQ, r0, 0, "out")
}

// restore4Prog, for getpeername and recvmsg on an IPv4 socket: the
// gateway, as a redirected socket's peer, is shown as the address asked
// for.
func restore4Prog(a *asm, m Maps, gw uint32) {
	a.movReg(r6, r1)
	a.ldx(sizeW, r2, r6, addrUserIP4)
	a.jmp32(jmpJNE, r2, gw, "out")
	redirected(a, m)
	a.ldx(sizeW, r2, r0, 12)
	a.stx(sizeW, r6, addrUserIP4, r2)
	a.label("out")
	a.returnOne()
}

// restore6Prog is restore4Prog for an IPv6 socket, whose peer is the
// gateway IPv4-mapped.
func restore6Prog(a *asm, m Maps, gw uint32) {
	a.movReg(r6, r1)
	for i, w := range []uint32{0, 0, mappedWord, gw} {
		a.ldx(sizeW, r2, r6, addrUserIP6+int16(4*i))
		a.jmp32(jmpJNE, r2, w, "out")
	}
	redirected(a, m)
	for i := int16(0); i < 16; i += 4 {
		a.ldx(sizeW, r2, r0, i)
		a.stx(sizeW, r6, addrUserIP6+i, r2)
	}
	a.label("out")
	a.returnOne()
}
