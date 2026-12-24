package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
)

// What golang.org/x/sys lacks of FreeBSD 15's system calls, or has as they
// were before FreeBSD 10.

const (
	sysSysctlByName = 570 // __sysctlbyname

	mntReadOnly = 0x1
	mntNoExec   = 0x4
	mntNoSUID   = 0x8
	mntAsync    = 0x40
	mntUpdate   = 0x10000
	mntForce    = 0x80000
	mntNoAtime  = 0x10000000

	jailCreate = 1
	jailNew    = 1 // JAIL_SYS_NEW
	jailShare  = 2 // JAIL_SYS_INHERIT

	siocAIFADDR     = 0x8044692b // with an in_aliasreq
	siocAIFADDR6    = 0x8088691b // with an in6_aliasreq
	siocGIFINFO6    = 0xc048696c // with an in6_ndireq
	siocSIFINFOFLAG = 0xc0486957 // likewise

	diocGIDENT = 0x41006489
	devfsRAdd  = 0xc0ec4400
)

func sysctlSet(name string, value []byte) error {
	n, err := unix.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, e := unix.Syscall6(sysSysctlByName, uintptr(unsafe.Pointer(n)), uintptr(len(name)), 0, 0, uintptr(unsafe.Pointer(&value[0])), uintptr(len(value)))
	if e != 0 {
		return fmt.Errorf("sysctl %s: %w", name, e)
	}
	return nil
}

func int32Bytes(v int32) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(v)) }

// param is a name and value of nmount or jail_set: value nil for a boolean.
type param struct {
	name  string
	value []byte
}

func text(name, value string) param   { return param{name, append([]byte(value), 0)} }
func flag(name string) param          { return param{name: name} }
func number(name string, v int) param { return param{name, int32Bytes(int32(v))} }

// withParams calls sys with params as iovecs, and an error message to fill
// in, which its error then has.
func withParams(sys uintptr, params []param, flags int) (int, error) {
	msg := make([]byte, 256)
	params = append(params[:len(params):len(params)], param{"errmsg", msg})
	iov := make([]unix.Iovec, 0, 2*len(params))
	var pin runtime.Pinner
	defer pin.Unpin()
	for _, p := range params {
		name := append([]byte(p.name), 0)
		pin.Pin(&name[0])
		iov = append(iov, unix.Iovec{Base: &name[0], Len: uint64(len(name))})
		var v unix.Iovec
		if len(p.value) > 0 {
			pin.Pin(&p.value[0])
			v = unix.Iovec{Base: &p.value[0], Len: uint64(len(p.value))}
		}
		iov = append(iov, v)
	}
	r, _, e := unix.Syscall(sys, uintptr(unsafe.Pointer(&iov[0])), uintptr(len(iov)), uintptr(flags))
	if e != 0 {
		if s, _, _ := strings.Cut(string(msg), "\x00"); s != "" {
			return 0, fmt.Errorf("%w (%s)", e, s)
		}
		return 0, e
	}
	return int(r), nil
}

// mount mounts a file system of type fs on dir, from a device if from is
// set.
func mount(fs, from, dir string, flags int, more ...param) error {
	params := []param{text("fstype", fs), text("fspath", dir)}
	if from != "" {
		params = append(params, text("from", from))
	}
	if _, err := withParams(unix.SYS_NMOUNT, append(params, more...), flags); err != nil {
		return fmt.Errorf("mounting %s on %s: %w", fs, dir, err)
	}
	return nil
}

func jailSet(params ...param) (int, error) {
	return withParams(unix.SYS_JAIL_SET, params, jailCreate)
}

func jailRemove(jid int) error {
	if _, _, e := unix.Syscall(unix.SYS_JAIL_REMOVE, uintptr(jid), 0, 0); e != 0 {
		return e
	}
	return nil
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// disks maps the serials of the guest's disks to their devices.
func disks() (map[string]string, error) {
	paths, err := filepath.Glob("/dev/vtbd[0-9]*")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range paths {
		if strings.ContainsAny(filepath.Base(p)[4:], "ps") {
			continue // a partition
		}
		fd, err := unix.Open(p, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, fmt.Errorf("opening %s: %w", p, err)
		}
		var id [256]byte
		err = ioctl(fd, diocGIDENT, unsafe.Pointer(&id))
		unix.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("the serial of %s: %w", p, err)
		}
		s, _, _ := strings.Cut(string(id[:]), "\x00")
		out[s] = p
	}
	return out, nil
}

// ifreq is a struct ifreq: a name, and 16 bytes that depend on the request.
type ifreq struct {
	name [16]byte
	data [16]byte
}

func newIfreq(name string) *ifreq {
	r := &ifreq{}
	copy(r.name[:15], name)
	return r
}

// interfaceWith is the name of the interface with address mac.
func interfaceWith(mac string) (string, error) {
	want, err := net.ParseMAC(mac)
	if err != nil {
		return "", err
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, i := range ifs {
		if i.HardwareAddr.String() == want.String() {
			return i.Name, nil
		}
	}
	return "", fmt.Errorf("no network device has the address %s", mac)
}

func inetSocket() (int, error) {
	return unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
}

// sockaddrIn is a as a struct sockaddr_in.
func sockaddrIn(a netip.Addr) (b [16]byte) {
	b[0], b[1] = 16, unix.AF_INET
	if a.Is4() {
		v := a.As4()
		copy(b[4:], v[:])
	}
	return b
}

func mask(bits int) netip.Addr {
	return netip.AddrFrom4([4]byte(net.CIDRMask(bits, 32)))
}

// tcpBuffer is what a TCP connection's buffers start at. FreeBSD's 64 KiB
// are one frame of an interface with runwhp's MTU: the sender then waits for
// an acknowledgment after each, which may come 40 ms later.
const tcpBuffer = 256 << 10

// widenTCP sets that for the calling process's network stack.
func widenTCP() error {
	for _, name := range []string{"net.inet.tcp.recvspace", "net.inet.tcp.sendspace"} {
		if err := sysctlSet(name, int32Bytes(tcpBuffer)); err != nil {
			return err
		}
	}
	return nil
}

// configure gives interface name an address, if a is valid, and an MTU, if
// mtu is set, and brings it up.
func configure(name string, a netip.Prefix, mtu int) error {
	fd, err := inetSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if mtu > 0 {
		r := newIfreq(name)
		binary.LittleEndian.PutUint32(r.data[:], uint32(mtu))
		if err := ioctl(fd, unix.SIOCSIFMTU, unsafe.Pointer(r)); err != nil {
			return fmt.Errorf("an MTU of %d for %s: %w", mtu, name, err)
		}
	}
	if a.IsValid() {
		var r struct {
			name                  [16]byte
			addr, broadcast, mask [16]byte
			vhid                  int32
		}
		copy(r.name[:15], name)
		r.addr, r.mask = sockaddrIn(a.Addr()), sockaddrIn(mask(a.Bits()))
		if !a.Addr().IsLoopback() {
			last := a.Masked().Addr().As4()
			m := mask(a.Bits()).As4()
			for i := range last {
				last[i] |= ^m[i]
			}
			r.broadcast = sockaddrIn(netip.AddrFrom4(last))
		}
		if err := ioctl(fd, siocAIFADDR, unsafe.Pointer(&r)); err != nil {
			return fmt.Errorf("address %s for %s: %w", a, name, err)
		}
	}
	r := newIfreq(name)
	if err := ioctl(fd, unix.SIOCGIFFLAGS, unsafe.Pointer(r)); err != nil {
		return fmt.Errorf("the flags of %s: %w", name, err)
	}
	binary.LittleEndian.PutUint16(r.data[:], binary.LittleEndian.Uint16(r.data[:])|unix.IFF_UP)
	if err := ioctl(fd, unix.SIOCSIFFLAGS, unsafe.Pointer(r)); err != nil {
		return fmt.Errorf("bringing up %s: %w", name, err)
	}
	return nil
}

// sockaddrIn6 is a as a struct sockaddr_in6.
func sockaddrIn6(a netip.Addr) (b [28]byte) {
	b[0], b[1] = 28, unix.AF_INET6
	v := a.As16()
	copy(b[8:], v[:])
	return b
}

// inet6 runs request req, with what arg points to, on a socket of IPv6.
func inet6(req uintptr, arg unsafe.Pointer) error {
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return ioctl(fd, req, arg)
}

// setIPv6 turns IPv6 on or off for interface name, before it is brought up.
// With it on, the interface gets a link-local address, and uses its addresses
// at once: the network gives each to one guest alone.
func setIPv6(name string, on bool) error {
	const disabled, autoLinkLocal, noDAD = 0x8, 0x20, 0x100 // ND6_IFF_
	var r struct {                                          // in6_ndireq
		name   [16]byte
		limits [5]uint32
		flags  uint32
		_      [32]byte
	}
	copy(r.name[:15], name)
	err := inet6(siocGIFINFO6, unsafe.Pointer(&r))
	if err == nil {
		r.flags &^= disabled | autoLinkLocal
		if on {
			r.flags |= autoLinkLocal | noDAD
		} else {
			r.flags |= disabled
		}
		err = inet6(siocSIFINFOFLAG, unsafe.Pointer(&r))
	}
	if err != nil {
		return fmt.Errorf("IPv6 for %s: %w", name, err)
	}
	return nil
}

// addIPv6 gives interface name the address a.
func addIPv6(name string, a netip.Prefix) error {
	const noDAD, forever = 0x20, 0xffffffff // IN6_IFF_NODAD, ND6_INFINITE_LIFETIME
	var r struct {                          // in6_aliasreq
		name                          [16]byte
		addr, dst, mask               [28]byte
		flags                         int32
		expire, preferred             int64
		validLifetime, prefixLifetime uint32
		vhid                          int32
		_                             [4]byte
	}
	copy(r.name[:15], name)
	r.addr = sockaddrIn6(a.Addr())
	r.mask = sockaddrIn6(netip.AddrFrom16([16]byte(net.CIDRMask(a.Bits(), 128))))
	r.flags, r.validLifetime, r.prefixLifetime = noDAD, forever, forever
	if err := inet6(siocAIFADDR6, unsafe.Pointer(&r)); err != nil {
		return fmt.Errorf("address %s for %s: %w", a, name, err)
	}
	return nil
}

// renameInterface names interface from to.
func renameInterface(from, to string) error {
	fd, err := inetSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	name := make([]byte, 16)
	copy(name[:15], to)
	r := struct { // a struct ifreq whose data is a pointer
		name [16]byte
		data *byte
		_    [8]byte
	}{data: &name[0]}
	copy(r.name[:15], from)
	if err := ioctl(fd, unix.SIOCSIFNAME, unsafe.Pointer(&r)); err != nil {
		return fmt.Errorf("naming %s %s: %w", from, to, err)
	}
	return nil
}

// defaultRoute makes gateway the way to every address of its family, which
// has none.
func defaultRoute(gateway netip.Addr) error {
	if err := routeMessage(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY|unix.RTF_STATIC, gateway); err != nil {
		return fmt.Errorf("the default route through %s: %w", gateway, err)
	}
	return nil
}

// noDefaultRoute takes away the default route of family's family, if there
// is one.
func noDefaultRoute(family netip.Addr) error {
	if err := routeMessage(unix.RTM_DELETE, 0, family); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("removing the default route: %w", err)
	}
	return nil
}

// routeMessage asks the kernel for a change to the default route of
// gateway's family, through gateway, or if that is no address, whichever.
func routeMessage(kind uint8, flags int32, gateway netip.Addr) error {
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	h := unix.RtMsghdr{Version: unix.RTM_VERSION, Type: kind, Flags: flags, Addrs: unix.RTA_DST | unix.RTA_NETMASK, Seq: 1}
	const n = int(unsafe.Sizeof(h))
	all := netip.IPv4Unspecified()
	if gateway.Is6() {
		all = netip.IPv6Unspecified()
	}
	list := []netip.Addr{all, all}
	if !gateway.IsUnspecified() { // else whichever it goes through
		h.Addrs |= unix.RTA_GATEWAY
		list = []netip.Addr{all, gateway, all}
	}
	var addrs []byte
	for _, a := range list {
		if a.Is4() {
			s := sockaddrIn(a)
			addrs = append(addrs, s[:]...)
		} else {
			s := sockaddrIn6(a)
			addrs = append(append(addrs, s[:]...), 0, 0, 0, 0) // aligned to 8
		}
	}
	h.Msglen = uint16(n + len(addrs))
	msg := append(append([]byte(nil), unsafe.Slice((*byte)(unsafe.Pointer(&h)), n)...), addrs...)
	_, err = unix.Write(fd, msg)
	return err
}

// moveToJail moves interface name into the network stack of jail jid.
func moveToJail(name string, jid int) error {
	fd, err := inetSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	r := newIfreq(name)
	binary.LittleEndian.PutUint32(r.data[:], uint32(jid))
	if err := ioctl(fd, unix.SIOCSIFVNET, unsafe.Pointer(r)); err != nil {
		return fmt.Errorf("moving %s into the container: %w", name, err)
	}
	return nil
}

// containerRules is the devfs ruleset of a container's /dev.
const containerRules = 4

// addDeviceRules makes the ruleset: all devices hidden but Docker's, and
// the page with Hyper-V's clock, which programs read the time from.
func addDeviceRules() error {
	type rule struct {
		magic, id        uint32
		conds, dswflags  int32
		pattern          [200]byte
		acts, bacts      int32
		uid, gid         uint32
		mode, includeSet uint16
	}
	fd, err := unix.Open("/dev", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	add := func(pattern string, act int32) error {
		r := rule{magic: 0xdb0a087a, id: containerRules << 16, acts: 1, bacts: act}
		if pattern != "" {
			r.conds = 2
			copy(r.pattern[:199], pattern)
		}
		return ioctl(fd, devfsRAdd, unsafe.Pointer(&r))
	}
	const hide, unhide = 1, 2
	err = add("", hide)
	for _, p := range []string{"null", "zero", "full", "random", "urandom", "crypto", "hv_tsc", "ptmx", "pts", "pts/*", "fd", "fd/*", "stdin", "stdout", "stderr"} {
		if err == nil {
			err = add(p, unhide)
		}
	}
	if err != nil {
		return fmt.Errorf("the rules of the container's devices: %w", err)
	}
	return nil
}

// openPTY makes a pseudo-terminal.
func openPTY() (master, slave *os.File, err error) {
	fd, _, e := unix.Syscall(unix.SYS_POSIX_OPENPT, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0, 0)
	if e != 0 {
		return nil, nil, fmt.Errorf("posix_openpt: %w", e)
	}
	var n int32
	if err := ioctl(int(fd), unix.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		unix.Close(int(fd))
		return nil, nil, err
	}
	unix.SetNonblock(int(fd), true)
	master = os.NewFile(fd, "ptmx")
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

// terminals are FreeBSD's, group tty's.
var terminals = guestproc.Terminal{Open: openPTY, Group: 4}

// endAcknowledged reports whether the host has acknowledged the end of a
// connection whose writing side was shut down, and so all that was written
// to it: its state, which a struct tcp_info begins with, is then past those
// that wait for that.
func endAcknowledged(fd int) bool {
	const established, lastAck = 4, 8
	var info [512]byte
	n := uint32(len(info))
	if _, _, e := unix.Syscall6(unix.SYS_GETSOCKOPT, uintptr(fd), unix.IPPROTO_TCP, unix.TCP_INFO, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&n)), 0); e != 0 {
		return true
	}
	return info[0] < established || info[0] > lastAck
}

// isBusy reports whether an unmount failed as something uses what it would
// unmount.
func isBusy(err error) bool { return errors.Is(err, unix.EBUSY) }
