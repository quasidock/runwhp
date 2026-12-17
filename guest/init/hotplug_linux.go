//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// hotplug is what init needs to give the container a network while it
// runs, or take one away, as docker network connect and disconnect do. The
// host puts the network's device on the PCI bus, or takes it off once init
// has had the kernel let go of it. Init has the kernel find it by
// rescanning the bus, which sysfs offers without PCI hotplug in the kernel.
//
// The files are opened while the initramfs is reachable: the container's
// /sys is read-only, and its /etc/hosts may be too. sys is for finding
// devices; init writes through its own sysfs if it has one (see initSys),
// since the container may have made this one read-only.
type hotplug struct {
	mu       sync.Mutex // one change at a time
	sys      int        // the initramfs's /sys, O_PATH, or -1
	hosts    *os.File   // etcDir's hosts, which is bound over /etc/hosts, or nil
	hostname string
	// root is the initramfs's root, O_PATH, or -1: a member init starts
	// there, below the container's root.
	root int
}

// hot is set once init has opened the files.
var hot atomic.Pointer[hotplug]

// openHotplug opens the files for later changes, before init enters the
// container's root.
func openHotplug(spec *guestspec.Spec) {
	h := &hotplug{sys: -1, root: -1, hostname: spec.Hostname}
	if fd, err := unix.Open("/sys", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		h.sys = fd
	} else {
		logf("opening /sys for network changes: %v", err)
	}
	if fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		h.root = fd
	} else {
		logf("opening / for members: %v", err)
	}
	if f, err := os.OpenFile(filepath.Join(etcDir, "hosts"), os.O_RDWR, 0); err == nil {
		h.hosts = f
	}
	hot.Store(h)
}

// hotplugWait is how long a device takes at most to appear, as its driver
// probes it, and to go.
const hotplugWait = 5 * time.Second

// A device the kernel let go of stays on the bus until the host takes it
// off, which it does once init has said so. A rescan meanwhile, for another
// change or member, would have the kernel find it again, bind a driver to
// it and move other devices' registers: so a rescan first waits for the
// host to have taken off what the kernel let go of, which it says with
// Control.Unplugged, for at most unplugWait, a variable for tests.
var unplugWait = 2 * time.Second

// leaving are the devices the kernel let go of that the host has not yet
// said are off the bus, by address.
var leaving = struct {
	sync.Mutex
	addrs   map[string]bool
	changed chan struct{} // closed, and replaced, as addrs shrinks
}{addrs: map[string]bool{}, changed: make(chan struct{})}

// left notes that the device at bdf, which the kernel let go of, is to
// leave the bus.
func left(bdf string) {
	leaving.Lock()
	leaving.addrs[bdf] = true
	leaving.Unlock()
}

// unplugged notes that the host has taken the devices at addrs off the bus.
func unplugged(addrs []string) {
	leaving.Lock()
	defer leaving.Unlock()
	for _, a := range addrs {
		delete(leaving.addrs, a)
	}
	close(leaving.changed)
	leaving.changed = make(chan struct{})
}

// rescan has the kernel look for new devices on the bus, once those it let
// go of have left it.
func (h *hotplug) rescan() error {
	deadline := time.After(unplugWait)
	for {
		leaving.Lock()
		n, changed := len(leaving.addrs), leaving.changed
		if n == 0 {
			leaving.Unlock()
			break
		}
		leaving.Unlock()
		select {
		case <-changed:
			continue
		case <-deadline:
		}
		leaving.Lock()
		logf("the host has not taken the devices at %v off the bus after %v: rescanning", slices.Sorted(maps.Keys(leaving.addrs)), unplugWait)
		clear(leaving.addrs)
		leaving.Unlock()
	}
	return h.write("bus/pci/rescan")
}

// changeNetwork makes the change c asks for, and answers it.
func changeNetwork(c *guestspec.NetworkChange) guestspec.NetworkChange {
	reply := guestspec.NetworkChange{Seq: c.Seq}
	h := hot.Load()
	if h == nil {
		reply.Error = "the container is still starting"
		return reply
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	start := time.Now()
	var err error
	switch {
	case c.Add != nil:
		reply.Name, reply.Present, err = h.add(c.Add)
		if err == nil {
			if err = h.route(c.Route); err != nil {
				// The host gives the address up: so does the guest.
				h.linkDown(reply.Name)
				reply.Name, reply.Present = "", h.release(c.Add.PCI)
			}
		}
	case c.Remove != nil:
		// The route first, so that it never names an interface that is
		// gone; but only once the interface is known to be the device.
		reply.Present = true
		if err = h.check(c.Remove); err == nil {
			if err = h.route(c.Route); err == nil {
				reply.Present, err = h.remove(c.Remove)
			}
		}
	default:
		err = h.route(c.Route)
	}
	if err != nil {
		reply.Error = err.Error()
		logf("network change: %v", err)
		return reply
	}
	if c.Embedded != "" {
		if up, err := netip.ParseAddr(c.Embedded); err == nil {
			setEmbeddedUpstream(up)
		}
	}
	h.editHosts(c)
	debugf("network change %d in %d µs", c.Seq, time.Since(start).Microseconds())
	return reply
}

// add has the kernel find n's device, then names and configures its
// interface; it reports the interface's name and whether the device is the
// guest's. A device that fails to come up is let go of again.
func (h *hotplug) add(n *guestspec.Network) (name string, present bool, err error) {
	mac, err := net.ParseMAC(n.MAC)
	if err != nil {
		return "", false, fmt.Errorf("network change: %w", err)
	}
	if n.Name == "" {
		return "", false, errors.New("network change: no interface name")
	}
	iface, ok := byMAC(mac)
	if !ok {
		if err := h.rescan(); err != nil {
			return "", false, fmt.Errorf("the guest's kernel cannot rescan its PCI bus: %w", err)
		}
		found := poll(hotplugWait, func() bool {
			iface, ok = byMAC(mac)
			return ok
		})
		if !found {
			present := h.exists(n.PCI)
			if present {
				present = h.release(n.PCI)
			}
			return "", present, fmt.Errorf("no network interface with address %s appeared at %s", n.MAC, n.PCI)
		}
	}
	fail := func(err error) (string, bool, error) {
		h.linkDown(iface.Name)
		return "", h.release(n.PCI), err
	}
	if err := h.isDevice(iface.Name, n.PCI); err != nil {
		// Not the device asked for: leave it be.
		return "", true, err
	}
	ifaces := []net.Interface{iface}
	if err := nameInterfaces(ifaces, []string{n.Name}); err != nil {
		return fail(err)
	}
	cfg := *n
	cfg.Gateway, cfg.Gateway6 = "", "" // the routes are the change's
	if err := configureInterface(ifaces[0], cfg); err != nil {
		return fail(err)
	}
	return ifaces[0].Name, true, nil
}

// check checks that n's interface, if the guest has it, is the device the
// host means.
func (h *hotplug) check(n *guestspec.Network) error {
	mac, err := net.ParseMAC(n.MAC)
	if err != nil {
		return fmt.Errorf("network change: %w", err)
	}
	if iface, ok := byMAC(mac); ok {
		return h.isDevice(iface.Name, n.PCI)
	}
	return nil
}

// remove takes n's interface down and has the kernel let go of its device;
// it reports whether the device is still the guest's.
func (h *hotplug) remove(n *guestspec.Network) (present bool, err error) {
	mac, err := net.ParseMAC(n.MAC)
	if err != nil {
		return true, fmt.Errorf("network change: %w", err)
	}
	iface, ok := byMAC(mac)
	if !ok {
		// Gone already, as after a change whose answer was lost.
		if h.exists(n.PCI) {
			return h.release(n.PCI), nil
		}
		return false, nil
	}
	if err := h.isDevice(iface.Name, n.PCI); err != nil {
		return true, err
	}
	h.linkDown(iface.Name)
	if h.release(n.PCI) {
		return true, fmt.Errorf("the guest's kernel kept the device at %s", n.PCI)
	}
	if !poll(hotplugWait, func() bool { _, ok := byMAC(mac); return !ok }) {
		return false, fmt.Errorf("%s stayed after its device went", iface.Name)
	}
	return false, nil
}

// route sets the default routes as r says, if it says: IPv4's, then
// IPv6's.
func (h *hotplug) route(r *guestspec.Route) error {
	if r == nil {
		return nil
	}
	if err := defaultRouteVia(r.MAC, r.Gateway, netip.IPv4Unspecified()); err != nil {
		return err
	}
	return defaultRouteVia(r.MAC6, r.Gateway6, netip.IPv6Unspecified())
}

// defaultRouteVia has the default route of family's family go through
// gateway out of the interface with MAC mac, or takes it away for no
// gateway.
func defaultRouteVia(mac, gateway string, family netip.Addr) error {
	if gateway == "" {
		if err := defaultRoute(routeDelete, family, 0); err != nil {
			return fmt.Errorf("removing the default route: %w", err)
		}
		return nil
	}
	gw, err := netip.ParseAddr(gateway)
	if err != nil || gw.Is4() != family.Is4() || gw.Is4In6() {
		return fmt.Errorf("network change: bad gateway %q", gateway)
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return fmt.Errorf("network change: %w", err)
	}
	iface, ok := byMAC(hw)
	if !ok {
		return fmt.Errorf("no network interface with address %s for the default route", mac)
	}
	if err := defaultRoute(routeReplace, gw, uint32(iface.Index)); err != nil {
		return fmt.Errorf("moving the default route to %s via %s: %w", iface.Name, gw, err)
	}
	return nil
}

// editHosts has the hosts file name the container at the address of the
// network it joined, and no longer at that of the one it left, as Docker
// does.
func (h *hotplug) editHosts(c *guestspec.NetworkChange) {
	if h.hosts == nil || h.hostname == "" {
		return
	}
	addrs := func(n *guestspec.Network) []string {
		if n == nil {
			return nil
		}
		var out []string
		for _, a := range []string{n.Address, n.Address6} {
			if p, err := netip.ParsePrefix(a); err == nil {
				out = append(out, p.Addr().String())
			}
		}
		return out
	}
	add, remove := addrs(c.Add), addrs(c.Remove)
	if len(add) == 0 && len(remove) == 0 {
		return
	}
	content, err := io.ReadAll(io.NewSectionReader(h.hosts, 0, 1<<20))
	if err != nil {
		logf("reading /etc/hosts: %v", err)
		return
	}
	edited := guestspec.EditHosts(string(content), h.hostname, add, remove)
	// In place, as the container sees this file through a bind mount.
	if err := h.hosts.Truncate(0); err == nil {
		_, err = h.hosts.WriteAt([]byte(edited), 0)
	}
	if err != nil {
		logf("writing /etc/hosts: %v", err)
	}
}

// release has the kernel let go of the device at bdf, as its sysfs remove
// file does: its driver unbinds as the write is served, but the device's
// sysfs directory can outlast the write a little. It reports whether the
// device is still there.
func (h *hotplug) release(bdf string) (present bool) {
	if err := h.write(path.Join("bus/pci/devices", bdf, "remove")); err != nil && !errors.Is(err, unix.ENOENT) {
		logf("removing %s: %v", bdf, err)
		return h.exists(bdf)
	}
	if !poll(hotplugWait, func() bool { return !h.exists(bdf) }) {
		return true
	}
	left(bdf)
	return false
}

// exists reports whether the kernel has a device at bdf.
func (h *hotplug) exists(bdf string) bool {
	return bdf != "" && unix.Faccessat(h.sys, path.Join("bus/pci/devices", bdf), unix.F_OK, 0) == nil
}

// isDevice checks that interface name is the device at bdf, so that init
// never takes away a device other than the one the host means. A virtio
// interface's class link, ../../devices/pci0000:00/0000:00:03.0/virtio7/
// net/eth1 say, passes through the PCI function its virtio device is on.
func (h *hotplug) isDevice(name, bdf string) error {
	buf := make([]byte, 256)
	n, err := unix.Readlinkat(h.sys, path.Join("class/net", name), buf)
	if err != nil {
		return fmt.Errorf("finding %s's device: %w", name, err)
	}
	link := string(buf[:n])
	if bdf == "" || !slices.Contains(strings.Split(link, "/"), bdf) {
		return fmt.Errorf("%s is the device at %s, not %s", name, link, bdf)
	}
	return nil
}

// write writes 1 to a sysfs file.
func (h *hotplug) write(name string) error {
	root := h.sys
	if initSys.private {
		if own := privateSys(); own >= 0 {
			root = own
		}
	}
	if root < 0 {
		return unix.EBADF
	}
	fd, err := unix.Openat(root, name, unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	_, err = unix.Write(fd, []byte("1"))
	return err
}

// linkDown clears IFF_UP on an interface, so that nothing more is sent
// through it as its device goes.
func (h *hotplug) linkDown(name string) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return
	}
	if unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr) == nil {
		ifr.SetUint16(ifr.Uint16() &^ unix.IFF_UP)
		unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
	}
}

// byMAC finds the interface with the address mac.
func byMAC(mac net.HardwareAddr) (net.Interface, bool) {
	all, _ := net.Interfaces()
	for _, iface := range all {
		if iface.HardwareAddr.String() == mac.String() {
			return iface, true
		}
	}
	return net.Interface{}, false
}
