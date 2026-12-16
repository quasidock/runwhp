//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// configureNetworks gives each interface the spec names, by its MAC
// address, its address and MTU, brings it up, and adds the default route
// through the one with a gateway. The kernel adds the route to each
// interface's own subnet. The container runs in init's network namespace,
// so this is the container's network.
func configureNetworks(ns []guestspec.Network) error {
	macs := make([]string, len(ns))
	for i, n := range ns {
		mac, err := net.ParseMAC(n.MAC)
		if err != nil {
			return fmt.Errorf("network spec: %w", err)
		}
		macs[i] = mac.String()
	}
	// virtio_net is built into the kernel, so the interfaces normally exist
	// before init starts; wait a little in case they do not.
	ifaces := make([]net.Interface, len(ns))
	found := poll(5*time.Second, func() bool {
		all, _ := net.Interfaces()
		clear(ifaces)
		missing := len(ns)
		for i, mac := range macs {
			for _, iface := range all {
				if iface.HardwareAddr.String() == mac {
					ifaces[i] = iface
					missing--
					break
				}
			}
		}
		return missing == 0
	})
	if !found {
		for i, iface := range ifaces {
			if iface.Name == "" {
				return fmt.Errorf("no network interface with address %s appeared; "+
					"if the kernel lacks virtio_net, pass --network none", ns[i].MAC)
			}
		}
	}
	names := make([]string, len(ns))
	for i, n := range ns {
		names[i] = n.Name
	}
	if err := nameInterfaces(ifaces, names); err != nil {
		return err
	}
	for i, n := range ns {
		if err := configureInterface(ifaces[i], n); err != nil {
			return err
		}
	}
	return nil
}

// nameInterfaces names the interfaces as names says, or eth0, eth1 and so
// on in the spec's order, as Docker names a container's networks. The
// kernel numbers them as their drivers probe them, which with
// driver_async_probe is in any order. They are still down, as the kernel
// allows a rename only then.
func nameInterfaces(ifaces []net.Interface, names []string) error {
	want := func(i int) string {
		if i < len(names) && names[i] != "" {
			return names[i]
		}
		return fmt.Sprintf("eth%d", i)
	}
	fd := -1
	rename := func(i int, name string) error {
		var req struct {
			name, newname [unix.IFNAMSIZ]byte
			_             [8]byte // the rest of struct ifreq
		}
		copy(req.name[:], ifaces[i].Name)
		copy(req.newname[:], name)
		if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCSIFNAME, uintptr(unsafe.Pointer(&req))); e != 0 {
			return fmt.Errorf("renaming network interface %s to %s: %w", ifaces[i].Name, name, e)
		}
		ifaces[i].Name = name
		return nil
	}
	for i := range ifaces {
		if ifaces[i].Name == want(i) {
			continue
		}
		if fd < 0 {
			var err error
			if fd, err = unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0); err != nil {
				return err
			}
			defer unix.Close(fd)
		}
		// Out of the way first, so that each name it wants is free.
		if err := rename(i, fmt.Sprintf("rename%d", ifaces[i].Index)); err != nil {
			return err
		}
	}
	for i := range ifaces {
		if ifaces[i].Name != want(i) {
			if err := rename(i, want(i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// configureInterface gives one interface its addresses, MTU and, if n has
// gateways, the default routes, and brings it up. An interface without an
// IPv6 address has IPv6 turned off, as Docker turns it off on a network
// without, so the guest sends nothing of IPv6's there; one with gets its
// address without duplicate address detection, which would only make the
// address wait a second: the network gives each address to one guest.
func configureInterface(iface net.Interface, n guestspec.Network) error {
	var prefix, prefix6 netip.Prefix
	var gateway, gateway6 netip.Addr
	var err error
	if n.Address != "" {
		if prefix, err = netip.ParsePrefix(n.Address); err != nil || !prefix.Addr().Is4() {
			return fmt.Errorf("network spec: bad address %q", n.Address)
		}
	}
	if n.Address6 != "" {
		if prefix6, err = netip.ParsePrefix(n.Address6); err != nil || !prefix6.Addr().Is6() || prefix6.Addr().Is4In6() {
			return fmt.Errorf("network spec: bad address %q", n.Address6)
		}
	}
	if !prefix.IsValid() && !prefix6.IsValid() {
		return fmt.Errorf("network spec: no address for %s", n.MAC)
	}
	if n.Gateway != "" {
		if gateway, err = netip.ParseAddr(n.Gateway); err != nil || !gateway.Is4() || !prefix.IsValid() {
			return fmt.Errorf("network spec: bad gateway %q", n.Gateway)
		}
	}
	if n.Gateway6 != "" {
		if gateway6, err = netip.ParseAddr(n.Gateway6); err != nil || !gateway6.Is6() || !prefix6.IsValid() {
			return fmt.Errorf("network spec: bad gateway %q", n.Gateway6)
		}
	}

	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifreq := func(req uint, set func(*unix.Ifreq) error) error {
		ifr, err := unix.NewIfreq(iface.Name)
		if err != nil {
			return err
		}
		if err := set(ifr); err != nil {
			return err
		}
		return unix.IoctlIfreq(fd, req, ifr)
	}
	if n.MTU > 0 {
		if err := ifreq(unix.SIOCSIFMTU, func(ifr *unix.Ifreq) error { ifr.SetUint32(uint32(n.MTU)); return nil }); err != nil {
			return fmt.Errorf("setting the MTU of %s to %d: %w", iface.Name, n.MTU, err)
		}
	}
	if !prefix6.IsValid() {
		if err := ipv6Conf(iface.Name, "disable_ipv6", "1"); err != nil {
			return err
		}
	}
	if prefix.IsValid() {
		ip := prefix.Addr().As4()
		if err := ifreq(unix.SIOCSIFADDR, func(ifr *unix.Ifreq) error { return ifr.SetInet4Addr(ip[:]) }); err != nil {
			return fmt.Errorf("setting the address of %s: %w", iface.Name, err)
		}
		mask := net.CIDRMask(prefix.Bits(), 32)
		if err := ifreq(unix.SIOCSIFNETMASK, func(ifr *unix.Ifreq) error { return ifr.SetInet4Addr(mask) }); err != nil {
			return fmt.Errorf("setting the netmask of %s: %w", iface.Name, err)
		}
	}
	if err := linkUp(fd, iface.Name); err != nil {
		return fmt.Errorf("bringing up %s: %w", iface.Name, err)
	}
	if prefix6.IsValid() {
		if err := netlinkDo(addressMessage(prefix6, uint32(iface.Index))); err != nil {
			return fmt.Errorf("setting the address of %s to %s: %w", iface.Name, prefix6, err)
		}
	}
	for _, gw := range []netip.Addr{gateway, gateway6} {
		if gw.IsValid() {
			if err := defaultRoute(routeAdd, gw, uint32(iface.Index)); err != nil {
				return fmt.Errorf("adding the default route via %s: %w", gw, err)
			}
		}
	}
	debugf("network: %s is %s %s, gateways %s %s, mtu %d", iface.Name, n.Address, n.Address6, n.Gateway, n.Gateway6, n.MTU)
	return nil
}

// ipv6ConfDir is /proc/sys/net/ipv6/conf, opened as init starts, while
// /proc/sys is writable, or nil: a container's is read-only by the time an
// interface is plugged in for a live network connect.
var ipv6ConfDir *os.File

func openIPv6Conf() {
	var err error
	if ipv6ConfDir, err = os.Open("/proc/sys/net/ipv6/conf"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logf("opening /proc/sys/net/ipv6/conf: %v", err)
	}
}

// ipv6Conf sets an interface's IPv6 sysctl. A kernel without IPv6 has
// none, and needs none set.
func ipv6Conf(iface, name, value string) error {
	var err error
	if ipv6ConfDir != nil {
		var fd int
		if fd, err = unix.Openat(int(ipv6ConfDir.Fd()), iface+"/"+name, unix.O_WRONLY|unix.O_CLOEXEC, 0); err == nil {
			_, err = unix.Write(fd, []byte(value))
			unix.Close(fd)
		}
	} else {
		err = os.WriteFile("/proc/sys/net/ipv6/conf/"+iface+"/"+name, []byte(value), 0)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("setting %s of %s: %w", name, iface, err)
	}
	return nil
}

// linkUp sets IFF_UP on an interface, using an AF_INET datagram socket fd.
func linkUp(fd int, name string) error {
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return linkUp(fd, "lo")
}

// What defaultRoute does to the default route: add it where there is none,
// put it in place of the one there is, or take it away.
type routeOp int

const (
	routeAdd routeOp = iota
	routeReplace
	routeDelete
)

// defaultRoute changes the default route of gateway's family with one
// rtnetlink request, and waits for the kernel's answer. Deleting a route
// that is not there is not an error, which IPv4 gives as ESRCH, IPv6 as
// ENOENT, and a kernel without IPv6 as EAFNOSUPPORT; a delete's gateway
// names only the family, as the unspecified address of it.
func defaultRoute(op routeOp, gateway netip.Addr, ifindex uint32) error {
	var ignore []syscall.Errno
	if op == routeDelete {
		ignore = []syscall.Errno{syscall.ESRCH, syscall.ENOENT, syscall.EAFNOSUPPORT}
	}
	return netlinkDo(routeMessage(op, gateway, ifindex), ignore...)
}

// netlinkDo sends one rtnetlink request and waits for the kernel's
// answer, taking the errors ignore lists as none.
func netlinkDo(msg []byte, ignore ...syscall.Errno) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR && len(m.Data) >= 4 {
			if errno := syscall.Errno(-int32(binary.NativeEndian.Uint32(m.Data))); errno != 0 {
				if slices.Contains(ignore, errno) {
					return nil
				}
				return errno
			}
			return nil
		}
	}
	return fmt.Errorf("no answer from the kernel")
}

// routeMessage encodes a request about the default route of gateway's
// family: a netlink header, a struct rtmsg, then, but for a delete, which
// matches any default route of the family in the main table, RTA_GATEWAY
// and RTA_OIF attributes.
func routeMessage(op routeOp, gateway netip.Addr, ifindex uint32) []byte {
	ne := binary.NativeEndian
	family, gw := byte(unix.AF_INET), gateway.AsSlice()
	if gateway.Is6() {
		family = unix.AF_INET6
	}
	length, kind, flags := uint32(32+len(gw)+8), uint16(unix.RTM_NEWROUTE), uint16(unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE)
	protocol, scope, typ := byte(unix.RTPROT_BOOT), byte(unix.RT_SCOPE_UNIVERSE), byte(unix.RTN_UNICAST)
	switch op {
	case routeAdd:
		flags |= unix.NLM_F_EXCL
	case routeReplace:
		flags |= unix.NLM_F_REPLACE
	case routeDelete:
		length, kind, flags = 28, unix.RTM_DELROUTE, unix.NLM_F_REQUEST|unix.NLM_F_ACK
		protocol, scope, typ = 0, unix.RT_SCOPE_NOWHERE, 0
	}
	b := make([]byte, 0, length)
	b = ne.AppendUint32(b, length) // nlmsg_len
	b = ne.AppendUint16(b, kind)
	b = ne.AppendUint16(b, flags)
	b = ne.AppendUint32(b, 1) // nlmsg_seq
	b = ne.AppendUint32(b, 0) // nlmsg_pid
	b = append(b,
		family,             // rtm_family
		0,                  // rtm_dst_len: the default route
		0,                  // rtm_src_len
		0,                  // rtm_tos
		unix.RT_TABLE_MAIN, // rtm_table
		protocol,           // rtm_protocol
		scope,              // rtm_scope
		typ,                // rtm_type
	)
	b = ne.AppendUint32(b, 0) // rtm_flags
	if op == routeDelete {
		return b
	}
	b = ne.AppendUint16(b, uint16(4+len(gw)))
	b = ne.AppendUint16(b, unix.RTA_GATEWAY)
	b = append(b, gw...)
	b = ne.AppendUint16(b, 8)
	b = ne.AppendUint16(b, unix.RTA_OIF)
	b = ne.AppendUint32(b, ifindex)
	return b
}

// addressMessage encodes a request to give interface ifindex the IPv6
// address and prefix p, without duplicate address detection: a netlink
// header, a struct ifaddrmsg, then IFA_LOCAL and IFA_ADDRESS attributes.
func addressMessage(p netip.Prefix, ifindex uint32) []byte {
	ne := binary.NativeEndian
	const length = 16 + 8 + 20 + 20
	b := make([]byte, 0, length)
	b = ne.AppendUint32(b, length)
	b = ne.AppendUint16(b, unix.RTM_NEWADDR)
	b = ne.AppendUint16(b, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL)
	b = ne.AppendUint32(b, 1) // nlmsg_seq
	b = ne.AppendUint32(b, 0) // nlmsg_pid
	b = append(b,
		unix.AF_INET6,          // ifa_family
		byte(p.Bits()),         // ifa_prefixlen
		unix.IFA_F_NODAD,       // ifa_flags
		unix.RT_SCOPE_UNIVERSE, // ifa_scope
	)
	b = ne.AppendUint32(b, ifindex)
	a := p.Addr().As16()
	for _, typ := range []uint16{unix.IFA_LOCAL, unix.IFA_ADDRESS} {
		b = ne.AppendUint16(b, 20)
		b = ne.AppendUint16(b, typ)
		b = append(b, a[:]...)
	}
	return b
}
