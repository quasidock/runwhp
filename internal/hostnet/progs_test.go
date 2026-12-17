package hostnet

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"testing"
)

// The tests run the programs in vm, a small eBPF interpreter of the
// instructions the assembler emits, with the helpers they call simulated:
// the kernel's verifier sees the same bytes in the guest's own tests.

// Regions of vm's address space: the context, the stack, and map values.
const (
	ctxBase   = 0x1000_0000
	stackBase = 0x2000_0000
	valueBase = 0x3000_0000
	stackSize = 512
)

var testMaps = Maps{Sockets: 3, Redirected: 4, Ring: 5, Auto: 6}

var testParams = Params{Gateway: netip.MustParseAddr("10.0.2.2")}

type vm struct {
	t      *testing.T
	ctx    []byte
	stack  [stackSize]byte
	maps   map[int]map[string][]byte // by fd, then key
	values [][]byte                  // looked-up values, at valueBase+64*i
	cookie uint64
	// local says whether a guest socket answers the tuple a lookup gives,
	// TCP or UDP; lookups records each lookup's helper and tuple.
	local   func(udp bool, tuple []byte) bool
	lookups []string
	notes   int // ring outputs
}

func newVM(t *testing.T, ctx []byte) *vm {
	return &vm{t: t, ctx: ctx, cookie: 42, maps: map[int]map[string][]byte{
		testMaps.Sockets: {}, testMaps.Redirected: {}, testMaps.Auto: {},
	}, local: func(bool, []byte) bool { return false }}
}

func (m *vm) mem(addr uint64, n int) []byte {
	switch {
	case addr >= ctxBase && addr+uint64(n) <= ctxBase+uint64(len(m.ctx)):
		return m.ctx[addr-ctxBase:][:n]
	case addr >= stackBase && addr+uint64(n) <= stackBase+stackSize:
		return m.stack[addr-stackBase:][:n]
	case addr >= valueBase:
		i, off := (addr-valueBase)/64, (addr-valueBase)%64
		if i < uint64(len(m.values)) && off+uint64(n) <= uint64(len(m.values[i])) {
			return m.values[i][off:][:n]
		}
	}
	m.t.Fatalf("access of %d bytes at %#x", n, addr)
	return nil
}

func load(b []byte) uint64 {
	switch len(b) {
	case 1:
		return uint64(b[0])
	case 2:
		return uint64(binary.LittleEndian.Uint16(b))
	case 4:
		return uint64(binary.LittleEndian.Uint32(b))
	}
	return binary.LittleEndian.Uint64(b)
}

func store(b []byte, v uint64) {
	switch len(b) {
	case 1:
		b[0] = byte(v)
	case 2:
		binary.LittleEndian.PutUint16(b, uint16(v))
	case 4:
		binary.LittleEndian.PutUint32(b, uint32(v))
	default:
		binary.LittleEndian.PutUint64(b, v)
	}
}

func sizeOf(op uint8) int {
	return map[uint8]int{sizeW: 4, sizeH: 2, sizeB: 1, sizeDW: 8}[op&0x18]
}

// run runs a program to its exit, and returns r0.
func (m *vm) run(code []byte) uint64 {
	var r [11]uint64
	r[1], r[10] = ctxBase, stackBase+stackSize
	for pc, steps := 0, 0; ; pc++ {
		if steps++; steps > 10000 || pc < 0 || 8*pc >= len(code) {
			m.t.Fatalf("pc %d after %d steps", pc, steps)
		}
		b := code[8*pc:]
		op, dst, src := b[0], b[1]&0x0f, b[1]>>4
		off, imm := int16(binary.LittleEndian.Uint16(b[2:])), int32(binary.LittleEndian.Uint32(b[4:]))
		switch op & 0x07 {
		case clsLD:
			r[dst] = uint64(uint32(imm)) | uint64(binary.LittleEndian.Uint32(b[12:]))<<32
			pc++
		case clsLDX:
			r[dst] = load(m.mem(r[src]+uint64(int64(off)), sizeOf(op)))
		case clsSTX:
			store(m.mem(r[dst]+uint64(int64(off)), sizeOf(op)), r[src])
		case clsST:
			store(m.mem(r[dst]+uint64(int64(off)), sizeOf(op)), uint64(int64(imm)))
		case clsALU64, clsALU:
			v := uint64(int64(imm))
			if op&srcX != 0 {
				v = r[src]
			}
			switch op & 0xf0 {
			case aluMOV:
				r[dst] = v
			case aluADD:
				r[dst] += v
			default:
				m.t.Fatalf("ALU op %#x", op)
			}
			if op&0x07 == clsALU {
				r[dst] = uint64(uint32(r[dst]))
			}
		case clsJMP, clsJMP32:
			a, k := r[dst], uint64(int64(imm))
			if op&0x07 == clsJMP32 {
				a, k = uint64(uint32(a)), uint64(uint32(k))
			}
			var jump bool
			switch op & 0xf0 {
			case jmpJA:
				jump = true
			case jmpJEQ:
				jump = a == k
			case jmpJNE:
				jump = a != k
			case jmpJGT:
				jump = a > k
			case jmpJLT:
				jump = a < k
			case jmpCALL:
				r[0] = m.call(imm, r[1:6])
				r[1], r[2], r[3], r[4], r[5] = 0xdead, 0xdead, 0xdead, 0xdead, 0xdead
			case jmpEXIT:
				return r[0]
			default:
				m.t.Fatalf("jump op %#x", op)
			}
			if jump {
				pc += int(off)
			}
		default:
			m.t.Fatalf("op %#x", op)
		}
	}
}

func (m *vm) call(fn int32, a []uint64) uint64 {
	mapOf := func(fd uint64) map[string][]byte {
		mp, ok := m.maps[int(fd)]
		if !ok {
			m.t.Fatalf("helper %d on map fd %d", fn, fd)
		}
		return mp
	}
	keySize := func(fd uint64) int {
		if int(fd) == testMaps.Sockets {
			return socketKeySize
		}
		return redirKeySize
	}
	valueSize := func(fd uint64) int {
		switch int(fd) {
		case testMaps.Sockets:
			return socketValueSize
		case testMaps.Auto:
			return autoValueSize
		}
		return redirValueSize
	}
	switch fn {
	case fnGetSocketCookie:
		if a[0] != ctxBase {
			m.t.Fatalf("cookie of %#x", a[0])
		}
		return m.cookie
	case fnMapLookupElem:
		v, ok := mapOf(a[0])[string(m.mem(a[1], keySize(a[0])))]
		if !ok {
			return 0
		}
		m.values = append(m.values, v)
		return valueBase + 64*uint64(len(m.values)-1)
	case fnMapUpdateElem:
		mapOf(a[0])[string(m.mem(a[1], keySize(a[0])))] = bytes.Clone(m.mem(a[2], valueSize(a[0])))
		return 0
	case fnMapDeleteElem:
		delete(mapOf(a[0]), string(m.mem(a[1], keySize(a[0]))))
		return 0
	case fnSkLookupTCP, fnSkLookupUDP:
		if a[0] != ctxBase || int32(a[3]) != currentNetns || a[4] != 0 {
			m.t.Fatalf("lookup args %x", a)
		}
		tuple := m.mem(a[1], int(a[2]))
		udp := fn == fnSkLookupUDP
		m.lookups = append(m.lookups, fmt.Sprintf("%v %x", udp, tuple))
		if m.local(udp, tuple) {
			return 0x5000_0000
		}
		return 0
	case fnSkRelease:
		if a[0] != 0x5000_0000 {
			m.t.Fatalf("release of %#x", a[0])
		}
		return 0
	case fnRingbufOutput:
		if int(a[0]) != testMaps.Ring || a[2] != 8 {
			m.t.Fatalf("ring output %x", a)
		}
		m.notes++
		return 0
	}
	m.t.Fatalf("helper %d", fn)
	return 0
}

func program(t *testing.T, name string, track, redirect bool) Program {
	t.Helper()
	ps, err := Programs(testMaps, testParams, track, redirect)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no program %s", name)
	return Program{}
}

// sockAddr is a struct bpf_sock_addr: an IPv4 or IPv6 address asked for,
// its port, and the socket's type.
func sockAddr(a netip.AddrPort, typ uint32) []byte {
	ctx := make([]byte, 80)
	if a.Addr().Is4() {
		b := a.Addr().As4()
		copy(ctx[addrUserIP4:], b[:])
	} else {
		b := a.Addr().As16()
		copy(ctx[addrUserIP6:], b[:])
	}
	binary.BigEndian.PutUint16(ctx[addrUserPort:], a.Port())
	binary.LittleEndian.PutUint32(ctx[addrType:], typ)
	return ctx
}

func ctxAddr(ctx []byte, v6 bool) netip.AddrPort {
	port := binary.BigEndian.Uint16(ctx[addrUserPort:])
	if v6 {
		return netip.AddrPortFrom(netip.AddrFrom16([16]byte(ctx[addrUserIP6:])), port)
	}
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte(ctx[addrUserIP4:])), port)
}

const sockStream = 1

func TestPrograms(t *testing.T) {
	names := func(track, redirect bool) string {
		ps, err := Programs(testMaps, testParams, track, redirect)
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, p := range ps {
			if len(p.Code)%8 != 0 || len(p.Code) == 0 || len(p.Code) > 4096*8 {
				t.Errorf("%s: %d bytes", p.Name, len(p.Code))
			}
			s = append(s, fmt.Sprintf("%s:%d/%d", p.Name, p.Type, p.Attach))
		}
		return fmt.Sprint(s)
	}
	for _, c := range []struct {
		track, redirect bool
		want            string
	}{
		{false, false, "[rw_release:9/34]"},
		{true, false, "[rw_release:9/34 rw_listen:13/3 rw_prebind4:18/8 rw_prebind6:18/9 rw_bind4:9/12 rw_bind6:9/13]"},
		{false, true, "[rw_release:9/34 rw_connect4:18/10 rw_sendmsg4:18/14 rw_connect6:18/11 rw_recvmsg4:18/19 rw_peer4:18/29 rw_recvmsg6:18/20 rw_peer6:18/30]"},
	} {
		if got := names(c.track, c.redirect); got != c.want {
			t.Errorf("track %v redirect %v: %s, want %s", c.track, c.redirect, got, c.want)
		}
	}
	// Every program ends by returning 1, letting the operation go on.
	ps, _ := Programs(testMaps, testParams, true, true)
	for _, p := range ps {
		if n := len(p.Code); !bytes.Equal(p.Code[n-16:], []byte{0xb7, 0, 0, 0, 1, 0, 0, 0, 0x95, 0, 0, 0, 0, 0, 0, 0}) {
			t.Errorf("%s ends % x", p.Name, p.Code[n-16:])
		}
	}
	if w := gatewayWord(netip.MustParseAddr("10.0.2.2")); w != 0x0202000a {
		t.Errorf("gatewayWord %#x", w)
	}
}

// Connecting or sending to loopback with no guest socket there goes to the
// gateway, and the address asked for is remembered; with one, or to any
// other address, the program changes nothing.
func TestRedirect4(t *testing.T) {
	for _, name := range []string{"rw_connect4", "rw_sendmsg4"} {
		p := program(t, name, false, true)
		for _, c := range []struct {
			to    string
			typ   uint32
			local bool
			want  string
			// lookup is the helper and tuple looked up, or "".
			lookup string
		}{
			{"127.0.0.1:8080", sockStream, false, "10.0.2.2:8080", "false 000000007f0000010000" + "1f90"},
			{"127.1.2.3:53", sockDgram, false, "10.0.2.2:53", "true 000000007f0102030000" + "0035"},
			{"127.0.0.1:8080", sockStream, true, "127.0.0.1:8080", "false 000000007f0000010000" + "1f90"},
			{"10.1.2.3:80", sockStream, false, "10.1.2.3:80", ""},
			{"128.0.0.1:80", sockStream, false, "128.0.0.1:80", ""},
		} {
			m := newVM(t, sockAddr(netip.MustParseAddrPort(c.to), c.typ))
			m.local = func(bool, []byte) bool { return c.local }
			if r := m.run(p.Code); r != 1 {
				t.Errorf("%s %s: returned %d", name, c.to, r)
			}
			if got := ctxAddr(m.ctx, false).String(); got != c.want {
				t.Errorf("%s %s: %s, want %s", name, c.to, got, c.want)
			}
			if got := fmt.Sprint(m.lookups); c.lookup == "" && got != "[]" || c.lookup != "" && got != "["+c.lookup+"]" {
				t.Errorf("%s %s: lookups %s, want %s", name, c.to, got, c.lookup)
			}
			redirected := c.want != c.to
			v, ok := m.maps[testMaps.Redirected][string(binary.NativeEndian.AppendUint64(nil, 42))]
			if ok != redirected {
				t.Errorf("%s %s: remembered %v", name, c.to, ok)
			} else if ok {
				want := netip.AddrFrom16([16]byte(v))
				if want != netip.AddrFrom16(netip.MustParseAddrPort(c.to).Addr().As16()) {
					t.Errorf("%s %s: remembered %s", name, c.to, want)
				}
			}
		}
	}
}

func TestRedirect6(t *testing.T) {
	p := program(t, "rw_connect6", false, true)
	for _, c := range []struct {
		to     string
		local  bool
		want   string
		lookup string
	}{
		{"[::1]:8080", false, "[::ffff:10.0.2.2]:8080", "false " + "00000000000000000000000000000000" + "00000000000000000000000000000001" + "0000" + "1f90"},
		{"[::1]:8080", true, "[::1]:8080", "false " + "00000000000000000000000000000000" + "00000000000000000000000000000001" + "0000" + "1f90"},
		{"[::ffff:127.0.0.5]:80", false, "[::ffff:10.0.2.2]:80", "false 000000007f0000050000" + "0050"},
		{"[::ffff:10.0.0.1]:80", false, "[::ffff:10.0.0.1]:80", ""},
		{"[::2]:80", false, "[::2]:80", ""},
		{"[fe80::1]:80", false, "[fe80::1]:80", ""},
		{"[2001:db8::1]:80", false, "[2001:db8::1]:80", ""},
	} {
		m := newVM(t, sockAddr(netip.MustParseAddrPort(c.to), sockStream))
		m.local = func(bool, []byte) bool { return c.local }
		m.run(p.Code)
		if got := ctxAddr(m.ctx, true).String(); got != c.want {
			t.Errorf("%s: %s, want %s", c.to, got, c.want)
		}
		if got := fmt.Sprint(m.lookups); c.lookup == "" && got != "[]" || c.lookup != "" && got != "["+c.lookup+"]" {
			t.Errorf("%s: lookups %s, want %s", c.to, got, c.lookup)
		}
		v, ok := m.maps[testMaps.Redirected][string(binary.NativeEndian.AppendUint64(nil, 42))]
		if ok != (c.want != c.to) || ok && netip.AddrFrom16([16]byte(v)) != netip.MustParseAddrPort(c.to).Addr() {
			t.Errorf("%s: remembered %x %v", c.to, v, ok)
		}
	}
}

// A redirected socket's peer, the gateway, shows as the address it asked
// for; another's, or another peer, as it is.
func TestRestore(t *testing.T) {
	key := string(binary.NativeEndian.AppendUint64(nil, 42))
	for _, c := range []struct {
		prog, peer, remembered, want string
	}{
		{"rw_peer4", "10.0.2.2:8080", "::ffff:127.0.0.1", "127.0.0.1:8080"},
		{"rw_recvmsg4", "10.0.2.2:53", "::ffff:127.0.0.53", "127.0.0.53:53"},
		{"rw_peer4", "10.0.2.2:8080", "", "10.0.2.2:8080"},
		{"rw_peer4", "10.0.2.3:8080", "::ffff:127.0.0.1", "10.0.2.3:8080"},
		{"rw_peer6", "[::ffff:10.0.2.2]:8080", "::1", "[::1]:8080"},
		{"rw_recvmsg6", "[::ffff:10.0.2.2]:53", "::ffff:127.0.0.1", "[::ffff:127.0.0.1]:53"},
		{"rw_peer6", "[::ffff:10.0.2.2]:8080", "", "[::ffff:10.0.2.2]:8080"},
		{"rw_peer6", "[::1]:8080", "::1", "[::1]:8080"},
	} {
		m := newVM(t, sockAddr(netip.MustParseAddrPort(c.peer), sockStream))
		if c.remembered != "" {
			a := netip.MustParseAddr(c.remembered).As16()
			m.maps[testMaps.Redirected][key] = a[:]
		}
		m.run(program(t, c.prog, false, true).Code)
		v6 := c.prog == "rw_peer6" || c.prog == "rw_recvmsg6"
		if got := ctxAddr(m.ctx, v6).String(); got != c.want {
			t.Errorf("%s %s remembered %q: %s, want %s", c.prog, c.peer, c.remembered, got, c.want)
		}
	}
}

// sockOps is a struct bpf_sock_ops at a TCP socket's listen, or another
// operation.
func sockOps(op uint32, a netip.AddrPort) []byte {
	ctx := make([]byte, 128)
	binary.LittleEndian.PutUint32(ctx[opsOp:], op)
	binary.NativeEndian.PutUint32(ctx[opsLocalPort:], uint32(a.Port()))
	if a.Addr().Is4() {
		binary.LittleEndian.PutUint32(ctx[opsFamily:], afInet)
		b := a.Addr().As4()
		copy(ctx[opsLocalIP4:], b[:])
	} else {
		binary.LittleEndian.PutUint32(ctx[opsFamily:], afInet6)
		b := a.Addr().As16()
		copy(ctx[opsLocalIP6:], b[:])
	}
	return ctx
}

// sock is a struct bpf_sock after a bind.
func sock(proto uint32, a netip.AddrPort) []byte {
	ctx := make([]byte, 80)
	binary.LittleEndian.PutUint32(ctx[sockProtocol:], proto)
	binary.NativeEndian.PutUint32(ctx[sockSrcPort:], uint32(a.Port()))
	if a.Addr().Is4() {
		binary.LittleEndian.PutUint32(ctx[sockFamily:], afInet)
		b := a.Addr().As4()
		copy(ctx[sockSrcIP4:], b[:])
	} else {
		binary.LittleEndian.PutUint32(ctx[sockFamily:], afInet6)
		b := a.Addr().As16()
		copy(ctx[sockSrcIP6:], b[:])
	}
	return ctx
}

func TestTracking(t *testing.T) {
	recorded := func(m *vm) string {
		var out []string
		for _, v := range m.maps[testMaps.Sockets] {
			s, ok := parseSocketValue(v)
			out = append(out, fmt.Sprintf("%s %s %v", s.Proto, netip.AddrPortFrom(s.Addr, s.Port), ok))
		}
		return fmt.Sprint(out)
	}
	for _, c := range []struct {
		prog string
		ctx  []byte
		want string
	}{
		{"rw_listen", sockOps(opTCPListen, netip.MustParseAddrPort("127.0.0.1:8080")), "[tcp 127.0.0.1:8080 true]"},
		{"rw_listen", sockOps(opTCPListen, netip.MustParseAddrPort("[::]:443")), "[tcp [::]:443 true]"},
		{"rw_listen", sockOps(opTCPListen+1, netip.MustParseAddrPort("0.0.0.0:80")), "[]"},
		{"rw_bind4", sock(ipprotoUDP, netip.MustParseAddrPort("0.0.0.0:5353")), "[udp 0.0.0.0:5353 true]"},
		// A port of the ephemeral range a server asked for.
		{"rw_bind4", sock(ipprotoUDP, netip.MustParseAddrPort("0.0.0.0:51910")), "[udp 0.0.0.0:51910 true]"},
		{"rw_bind4", sock(ipprotoTCP, netip.MustParseAddrPort("0.0.0.0:80")), "[]"},
		{"rw_bind6", sock(ipprotoUDP, netip.MustParseAddrPort("[::1]:9999")), "[udp [::1]:9999 true]"},
	} {
		m := newVM(t, c.ctx)
		m.run(program(t, c.prog, true, false).Code)
		if got := recorded(m); got != c.want {
			t.Errorf("%s % x: %s, want %s", c.prog, c.ctx[:16], got, c.want)
		}
		if want := len(m.maps[testMaps.Sockets]); m.notes != want {
			t.Errorf("%s: %d notes, %d sockets", c.prog, m.notes, want)
		}
	}

	// A UDP bind that asks for port 0 marks the socket, whose post-bind
	// then records nothing, and unmarks it; one that asks for a port
	// unmarks it, for a bind that failed. TCP's are left alone.
	key := string(binary.NativeEndian.AppendUint64(nil, 42))
	for _, c := range []struct {
		prebind []byte
		marked  bool
		want    string
	}{
		{sockAddr(netip.MustParseAddrPort("0.0.0.0:0"), sockDgram), true, "[]"},
		{sockAddr(netip.MustParseAddrPort("0.0.0.0:51910"), sockDgram), false, "[udp 0.0.0.0:51910 true]"},
		{sockAddr(netip.MustParseAddrPort("0.0.0.0:0"), sockStream), false, "[udp 0.0.0.0:51910 true]"},
	} {
		m := newVM(t, c.prebind)
		m.maps[testMaps.Auto]["other..."] = make([]byte, autoValueSize)
		if c.prebind[addrType] == sockDgram && c.prebind[addrUserPort+1] != 0 {
			m.maps[testMaps.Auto][key] = make([]byte, autoValueSize) // from a bind that failed
		}
		m.run(program(t, "rw_prebind4", true, false).Code)
		if _, ok := m.maps[testMaps.Auto][key]; ok != c.marked || len(m.maps[testMaps.Auto]) != 1+map[bool]int{true: 1}[c.marked] {
			t.Errorf("prebind % x: marked %v, %d marks; want %v", c.prebind[:36], ok, len(m.maps[testMaps.Auto]), c.marked)
		}
		m.ctx = sock(ipprotoUDP, netip.MustParseAddrPort("0.0.0.0:51910"))
		m.run(program(t, "rw_bind4", true, false).Code)
		if got := recorded(m); got != c.want || len(m.maps[testMaps.Auto]) != 1 {
			t.Errorf("prebind % x, then bind: %s, %d marks; want %s", c.prebind[:36], got, len(m.maps[testMaps.Auto]), c.want)
		}
	}

	// A socket's release forgets it, and wakes the reader if it was a
	// listener's; either way it is forgotten among those redirected and
	// those marked.
	for _, listening := range []bool{true, false} {
		m := newVM(t, make([]byte, 80))
		if listening {
			m.maps[testMaps.Sockets][key] = make([]byte, socketValueSize)
		}
		m.maps[testMaps.Redirected][key] = make([]byte, redirValueSize)
		m.maps[testMaps.Redirected]["other..."] = make([]byte, redirValueSize)
		m.maps[testMaps.Auto][key] = make([]byte, autoValueSize)
		m.run(program(t, "rw_release", true, true).Code)
		if len(m.maps[testMaps.Sockets]) != 0 || len(m.maps[testMaps.Redirected]) != 1 || len(m.maps[testMaps.Auto]) != 0 || m.notes != map[bool]int{true: 1}[listening] {
			t.Errorf("release, listening %v: %d sockets, %d redirected, %d marked, %d notes", listening, len(m.maps[testMaps.Sockets]), len(m.maps[testMaps.Redirected]), len(m.maps[testMaps.Auto]), m.notes)
		}
	}
}
