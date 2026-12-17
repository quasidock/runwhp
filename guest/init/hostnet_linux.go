//go:build linux

package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hostnet"
)

// A container on the host's network (Spec.HostNetwork) has cgroup BPF
// programs on the pod's cgroup, which covers it, what runs in it with
// exec, and its members: one set sends what they send to loopback, with no
// socket of the guest's there, to the gateway, which takes it to the
// host's loopback; another keeps the sockets they listen on, which init
// reports to the host, to publish on the same ports. The programs load
// while the root is prepared. On a kernel without cgroup BPF, init reads
// the listening sockets from /proc/net instead, every pollListenersEvery,
// and the container's loopback stays its own.

// hostNetLoading is the programs' load, started by prepareHostNet, or nil.
var hostNetLoading *hostNetLoad

type hostNetLoad struct {
	done  chan struct{}
	l     *hostnet.Loaded
	err   error
	took  time.Duration
	guest netip.Addr // the default link's address, which the host reaches
}

// prepareHostNet starts loading the programs the spec asks for.
func prepareHostNet(spec *guestspec.Spec) {
	hn := spec.HostNetwork
	if hn == nil || asMember || spec.Serve != "" || !hn.Redirect && !hn.Publish {
		return
	}
	h := &hostNetLoad{done: make(chan struct{})}
	hostNetLoading = h
	var p hostnet.Params
	if p.Gateway, h.guest, h.err = hostNetAddrs(spec.Networks); h.err != nil {
		close(h.done)
		return
	}
	go func() {
		defer close(h.done)
		start := time.Now()
		h.l, h.err = hostnet.Prepare(p, hn.Publish, hn.Redirect)
		h.took = time.Since(start)
	}()
}

// hostNetAttached is closed once the programs are attached to the pod's
// cgroup, or have failed to be: the container's process starts after.
var hostNetAttached chan struct{}

// waitHostNet waits for the programs, before the container's process
// starts.
func waitHostNet() {
	if hostNetAttached == nil {
		return
	}
	t := time.Now()
	<-hostNetAttached
	debugf("waited %v for the host network's programs", time.Since(t))
}

// hostNetAddrs are the gateway's and the guest's IPv4 addresses on the
// first network, the default one.
func hostNetAddrs(ns []guestspec.Network) (gw, guest netip.Addr, err error) {
	if len(ns) == 0 {
		return gw, guest, errors.New("the guest has no network")
	}
	gw, err = netip.ParseAddr(ns[0].Gateway)
	if err != nil || !gw.Is4() {
		return gw, guest, fmt.Errorf("the first network's gateway %q is not IPv4", ns[0].Gateway)
	}
	pfx, err := netip.ParsePrefix(ns[0].Address)
	if err != nil || !pfx.Addr().Is4() {
		return gw, guest, fmt.Errorf("the first network's address %q is not IPv4", ns[0].Address)
	}
	return gw, pfx.Addr(), nil
}

// ephemeralPorts is the guest's ip_local_port_range, the range Linux
// gives a socket bound to port 0, or Linux's default: polling /proc/net,
// which cannot tell, init takes a UDP socket bound to a port in it for a
// client's.
func ephemeralPorts() (low, high uint16) {
	low, high = 32768, 60999
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return
	}
	l, err1 := strconv.ParseUint(f[0], 10, 16)
	h, err2 := strconv.ParseUint(f[1], 10, 16)
	if err1 != nil || err2 != nil || l > h {
		return
	}
	return uint16(l), uint16(h)
}

// startHostNet opens the pod's cgroup and, with Publish, has the host's
// connections to a port reach a listener on loopback, before the
// container's root hides the hierarchy and /proc/sys; then, while the
// container starts, attaches the programs, once loaded, and starts
// reporting the ports the container listens on.
func startHostNet(spec *guestspec.Spec, ctl *controller) {
	h := hostNetLoading
	if h == nil {
		return
	}
	// Without the default link's addresses there is nothing to publish
	// through.
	publish := spec.HostNetwork.Publish && h.guest.IsValid()
	if publish {
		dev := cmp.Or(spec.Networks[0].Name, "eth0")
		if err := os.WriteFile("/proc/sys/net/ipv4/conf/"+dev+"/route_localnet", []byte("1"), 0); err != nil {
			logf("host network: route_localnet on %s: %v; ports the container listens on at 127.0.0.1 alone are not reached", dev, err)
		}
		// The DNAT rules come later, as the container listens.
		growConntrack()
	}
	cg, err := -1, error(nil)
	if pod == nil {
		err = errors.New("the pod has no cgroup")
	} else {
		cg, err = hostnet.OpenCgroup(podCgroupDir)
	}
	hostNetAttached = make(chan struct{})
	go attachHostNet(h, cg, err, publish, ctl)
}

// attachHostNet attaches the loaded programs to the cgroup open as cg,
// unless err, and starts reporting the ports the container listens on.
func attachHostNet(h *hostNetLoad, cg int, err error, publish bool, ctl *controller) {
	defer close(hostNetAttached)
	<-h.done
	if err == nil {
		err = h.err
	}
	if err == nil {
		err = h.l.AttachFD(cg, podCgroupDir)
	}
	if cg >= 0 {
		unix.Close(cg)
	}
	if err != nil {
		if h.l != nil {
			h.l.Close()
		}
		if !publish {
			logf("host network: %v; the container's loopback stays its own", err)
			return
		}
		logf("host network: %v; the container's loopback stays its own, and init looks for the ports it listens on every %v", err, pollListenersEvery)
	} else {
		stamp("host network attached")
		debugf("host network programs loaded in %d µs", h.took.Microseconds())
	}
	if !publish {
		return
	}
	t := &listenTracker{guest: h.guest, send: func(c *guestspec.ListenChange) { ctl.send(guestspec.Event{Listen: c}) }}
	if err != nil {
		go pollListeners(t)
		return
	}
	go func() {
		for {
			if err := h.l.Wait(); err != nil {
				logf("host network: waiting for sockets: %v", err)
				return
			}
			socks, err := h.l.Sockets()
			if err != nil {
				logf("host network: %v", err)
				return
			}
			t.update(socks)
		}
	}()
}

// pollListenersEvery is how often init reads /proc/net for the ports the
// container listens on, where it cannot keep them with cgroup BPF.
const pollListenersEvery = 250 * time.Millisecond

// pollListeners reads the listening sockets from /proc/net every
// pollListenersEvery, and passes them to t.
func pollListeners(t *listenTracker) {
	low, high := ephemeralPorts()
	for {
		socks, err := hostnet.Listening(low, high)
		if err != nil {
			logf("host network: %v", err)
			return
		}
		t.update(socks)
		time.Sleep(pollListenersEvery)
	}
}

// listenTracker turns the listening sockets into the ports to publish and
// the DNAT rules for those only loopback serves, and passes on each change.
type listenTracker struct {
	guest netip.Addr
	send  func(*guestspec.ListenChange)
	ports map[guestspec.Listener]bool
	rules []dnatRule
	// apply installs the rules; nftSend's batch by default.
	apply func([]dnatRule) error
}

func (t *listenTracker) update(socks []hostnet.Socket) {
	ports, rules := listening(socks)
	if !slices.Equal(rules, t.rules) {
		// Before the host publishes the ports they serve.
		apply := t.apply
		if apply == nil {
			apply = func(rs []dnatRule) error { return nftSend(hostNetDNATBatch(t.guest, rs)) }
		}
		if err := apply(rules); err != nil {
			logf("host network: forwarding to loopback: %v", err)
		}
		t.rules = rules
	}
	var c guestspec.ListenChange
	for p := range ports {
		if !t.ports[p] {
			c.Add = append(c.Add, p)
		}
	}
	for p := range t.ports {
		if !ports[p] {
			c.Remove = append(c.Remove, p)
		}
	}
	t.ports = ports
	if len(c.Add) == 0 && len(c.Remove) == 0 {
		return
	}
	sortListeners(c.Add)
	sortListeners(c.Remove)
	t.send(&c)
}

func sortListeners(ls []guestspec.Listener) {
	slices.SortFunc(ls, func(a, b guestspec.Listener) int {
		return cmp.Or(strings.Compare(a.Proto, b.Proto), cmp.Compare(a.Port, b.Port))
	})
}

// listening are the ports to publish, and the DNAT rules, in order, for
// those that IPv4 loopback alone serves. A port is published if a socket
// on it listens beyond loopback, or at an IPv4 loopback address, which the
// host reaches through DNAT; one that only ::1 serves is not, since the
// host's connections come to the guest over IPv4.
func listening(socks []hostnet.Socket) (map[guestspec.Listener]bool, []dnatRule) {
	type state struct {
		wide  bool
		loop4 netip.Addr
	}
	states := map[guestspec.Listener]*state{}
	for _, s := range socks {
		k := guestspec.Listener{Proto: s.Proto, Port: s.Port}
		st := states[k]
		if st == nil {
			st = &state{}
			states[k] = st
		}
		a := s.Addr.Unmap()
		switch {
		case a.Is4() && a.IsLoopback():
			// 127.0.0.1 before others, for a port several serve.
			if !st.loop4.IsValid() || a.Less(st.loop4) {
				st.loop4 = a
			}
		case a.IsLoopback():
		default:
			st.wide = true
		}
	}
	ports := map[guestspec.Listener]bool{}
	var rules []dnatRule
	for k, st := range states {
		if !st.wide && !st.loop4.IsValid() {
			continue
		}
		ports[k] = true
		if !st.wide {
			proto := uint8(unix.IPPROTO_TCP)
			if k.Proto == "udp" {
				proto = unix.IPPROTO_UDP
			}
			rules = append(rules, dnatRule{proto, k.Port, st.loop4})
		}
	}
	slices.SortFunc(rules, func(a, b dnatRule) int {
		return cmp.Or(cmp.Compare(a.proto, b.proto), cmp.Compare(a.port, b.port), a.to.Compare(b.to))
	})
	return ports, rules
}
