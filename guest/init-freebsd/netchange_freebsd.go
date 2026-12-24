package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// Networks that the container joins and leaves while it runs: the host puts
// a network device on the bus, or takes it off once the kernel has let go
// of it.

const (
	// devctl2's requests, with a devreq.
	devRescan = 0x80984409
	devDelete = 0x8098440a

	// unplugWait bounds the wait for the host to take a device off the bus.
	unplugWait = 2 * time.Second
)

// networks are the container's as they change.
var networks struct {
	mu   sync.Mutex
	spec *guestspec.Spec // once the container is made
	jail int             // the jail with its network stack
	// resolv is what init last wrote to /etc/resolv.conf.
	resolv string
}

// leaving are the devices the kernel has let go of and the host has not
// taken off the bus yet: a rescan would find them again.
var leaving = struct {
	mu      sync.Mutex
	addrs   map[string]bool
	changed chan struct{}
}{addrs: map[string]bool{}, changed: make(chan struct{}, 1)}

// unplugged is told what the host has taken off the bus.
func unplugged(addrs []string) {
	leaving.mu.Lock()
	for _, a := range addrs {
		delete(leaving.addrs, a)
	}
	leaving.mu.Unlock()
	select {
	case leaving.changed <- struct{}{}:
	default:
	}
}

// devctl asks the kernel's device tree for something of the device name.
func devctl(req uintptr, name string, flags int32) error {
	fd, err := unix.Open("/dev/devctl2", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	r := struct { // a devreq
		name  [128]byte
		flags int32
		_     [4]byte
		data  [16]byte
	}{flags: flags}
	copy(r.name[:127], name)
	return ioctl(fd, req, unsafe.Pointer(&r))
}

// rescanPCI has the kernel look for devices that were put on the bus.
func rescanPCI() error {
	for deadline := time.After(unplugWait); ; {
		leaving.mu.Lock()
		n := len(leaving.addrs)
		leaving.mu.Unlock()
		if n == 0 {
			break
		}
		select {
		case <-leaving.changed:
			continue
		case <-deadline:
		}
		logf("the host has not taken %d devices off the bus after %v: rescanning", n, unplugWait)
		break
	}
	if err := devctl(devRescan, "pci0", 0); err != nil {
		return fmt.Errorf("the guest's kernel cannot rescan its PCI bus: %w", err)
	}
	return nil
}

// releasePCI has the kernel let go of the device at an address as Linux
// writes it, 0000:00:03.0 say, and reports whether it still has it.
func releasePCI(addr string) (present bool) {
	name, err := freebsdPCI(addr)
	if err == nil {
		leaving.mu.Lock()
		leaving.addrs[addr] = true
		leaving.mu.Unlock()
		const force = 1
		err = devctl(devDelete, name, force)
	}
	if err != nil && !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENXIO) {
		logf("letting go of the device at %s: %v", addr, err)
		unplugged([]string{addr})
		return true
	}
	return false
}

// freebsdPCI is an address of a PCI device as FreeBSD names it, pci0:0:3:0.
func freebsdPCI(addr string) (string, error) {
	var domain, bus, slot, function uint32
	if n, err := fmt.Sscanf(addr, "%x:%x:%x.%x", &domain, &bus, &slot, &function); n != 4 || err != nil {
		return "", fmt.Errorf("%q is no PCI address", addr)
	}
	return fmt.Sprintf("pci%d:%d:%d:%d", domain, bus, slot, function), nil
}

// changeNetwork makes the change c asks for, and answers it.
func changeNetwork(c *guestspec.NetworkChange) guestspec.NetworkChange {
	reply := guestspec.NetworkChange{Seq: c.Seq}
	networks.mu.Lock()
	defer networks.mu.Unlock()
	if networks.spec == nil {
		reply.Error = "the container is still starting"
		return reply
	}
	start := time.Now()
	var err error
	switch {
	case c.Add != nil:
		if reply.Name, err = addNetwork(c.Add, c.Route); err != nil {
			reply.Name, reply.Present = "", releasePCI(c.Add.PCI)
		}
	case c.Remove != nil:
		// The route first, so that it never names an interface that is gone.
		if err = inNetJail(netChangeSpec{Route: c.Route}); err != nil {
			reply.Present = true
		} else if reply.Present = releasePCI(c.Remove.PCI); reply.Present {
			err = fmt.Errorf("the guest's kernel kept the device at %s", c.Remove.PCI)
		}
	default:
		err = inNetJail(netChangeSpec{Route: c.Route})
	}
	if err != nil {
		reply.Error = err.Error()
		logf("network change: %v", err)
		return reply
	}
	if err := editEtc(c); err != nil {
		logf("network change: %v", err)
	}
	debugf("network change %d in %d ms", c.Seq, time.Since(start).Milliseconds())
	return reply
}

// addNetwork gives the container the network n, whose device is on the bus,
// and then the default routes r, if set, and returns its interface's name:
// the driver's, vtnet1 say, as of those the container started with, unless
// the network gives its interfaces names of their own.
func addNetwork(n *guestspec.Network, r *guestspec.Route) (string, error) {
	name, err := interfaceWith(n.MAC)
	if err != nil {
		if err := rescanPCI(); err != nil {
			return "", err
		}
		if name, err = interfaceWith(n.MAC); err != nil {
			return "", fmt.Errorf("%w at %s", err, n.PCI)
		}
	}
	if err := moveToJail(name, networks.jail); err != nil {
		return "", err
	}
	add := *n
	if num, ok := strings.CutPrefix(n.Name, "eth"); ok && strings.Trim(num, "0123456789") == "" {
		add.Name = name // Linux's
	}
	return add.Name, inNetJail(netChangeSpec{Interface: name, Add: &add, Route: r})
}

// netChangeSpec is a change that the network helper makes in the jail with
// the container's network stack, which only a process in it reaches.
type netChangeSpec struct {
	// Interface is Add's, which the kernel has just made.
	Interface string
	Add       *guestspec.Network
	Route     *guestspec.Route
}

const netChangeHelperArg = "net-change-helper"

func inNetJail(c netChangeSpec) error {
	if c.Add == nil && c.Route == nil {
		return nil
	}
	arg, _ := json.Marshal(c)
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	_, done, err := children.Start(func() (int, error) {
		return syscall.ForkExec("/init", []string{"init", netChangeHelperArg, string(arg)},
			&syscall.ProcAttr{Files: []uintptr{0, w.Fd(), w.Fd()}, Sys: &syscall.SysProcAttr{Jail: networks.jail}})
	})
	w.Close()
	if err != nil {
		return fmt.Errorf("starting the network helper: %w", err)
	}
	out, _ := io.ReadAll(r)
	if code := guestproc.ExitCode(<-done); code != 0 {
		return errors.New(strings.TrimSpace(string(out)))
	}
	return nil
}

func netChangeHelper() {
	var c netChangeSpec
	err := json.Unmarshal([]byte(os.Args[2]), &c)
	if err == nil && c.Add != nil {
		n := *c.Add
		n.Gateway, n.Gateway6 = "", "" // the routes are the change's
		err = joinNetwork(c.Interface, n)
	}
	if err == nil && c.Route != nil {
		err = setDefaultRoutes(c.Route)
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

// setDefaultRoutes has the default routes go as r says, or takes one away
// that has no gateway. The kernel finds the interface by the gateway, which
// is on its network.
func setDefaultRoutes(r *guestspec.Route) error {
	for _, g := range []struct {
		gateway string
		family  netip.Addr
	}{{r.Gateway, netip.IPv4Unspecified()}, {r.Gateway6, netip.IPv6Unspecified()}} {
		if err := noDefaultRoute(g.family); err != nil {
			return err
		}
		if g.gateway == "" {
			continue
		}
		gw, err := netip.ParseAddr(g.gateway)
		if err == nil {
			err = defaultRoute(gw)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// editEtc has /etc/hosts name the container at the address of the network it
// joined, and no longer at that of the one it left, as Docker does, and has
// /etc/resolv.conf name the gateway that now answers DNS, unless the
// container has written it anew.
func editEtc(c *guestspec.NetworkChange) error {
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
	edit := func(p string, change func(string) string) error {
		host, err := inRoot(p)
		if err != nil {
			return err
		}
		old, err := os.ReadFile(host)
		if err != nil {
			return err
		}
		if now := change(string(old)); now != string(old) {
			return os.WriteFile(host, []byte(now), 0o644)
		}
		return nil
	}
	spec := networks.spec
	var errs []error
	if spec.Hostname != "" {
		errs = append(errs, edit("/etc/hosts", func(s string) string {
			return guestspec.EditHosts(s, spec.Hostname, addrs(c.Add), addrs(c.Remove))
		}))
	}
	if c.Embedded != "" && spec.Resolv != nil {
		resolv := *spec.Resolv
		resolv.Nameservers, resolv.Embedded = []string{c.Embedded}, c.Embedded
		now := guestproc.ResolvFile(&resolv, false)
		errs = append(errs, edit("/etc/resolv.conf", func(s string) string {
			if s != networks.resolv {
				return s
			}
			networks.resolv = now
			return now
		}))
	}
	return errors.Join(errs...)
}

// netJailOf notes the jail with the container's network stack, and the spec
// its networks were made by: from then on they can change.
func netJailOf(spec *guestspec.Spec, jid int) {
	networks.mu.Lock()
	defer networks.mu.Unlock()
	networks.spec, networks.jail = spec, jid
	networks.resolv = etcFiles(spec)["/etc/resolv.conf"]
	debugf("the network's jail is %s", strconv.Itoa(jid))
}
