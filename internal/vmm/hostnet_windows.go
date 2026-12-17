package vmm

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
)

// hostNetworkHostnameAddr is where a container on the host's network
// finds its hostname, the host's, as on a Linux host's /etc/hosts.
const hostNetworkHostnameAddr = "127.0.1.1"

// maxHostPorts is how many ports a container on the host's network has
// published at most; a port beyond them stays the container's own, and
// the log says so.
const maxHostPorts = 1024

// hostPorts publishes the ports a container on the host's network listens
// on, as init reports them (Event.Listen), on the same ports of the host's
// publish addresses, and withdraws them as the container stops listening.
// A port that cannot be published, as one the host uses already, stays
// the container's own, and the log says why: Docker on Linux fails the
// container's bind instead.
type hostPorts struct {
	// addrs are where ports are published: if nil, the default publish
	// addresses, found as the first port is.
	addrs  []netip.Addr
	target *netstack.Stack
	logf   func(string, ...any)
	// warnf says why a port stays the container's own: in runwhp's own
	// messages, which the container's runwhp.log keeps, rather than in
	// --debug's alone.
	warnf func(string, ...any)

	// qmu guards the changes init sent and not yet applied, which one
	// goroutine at a time applies in order, so that deliver need not wait
	// for sockets to open.
	qmu      sync.Mutex
	queue    []*guestspec.ListenChange
	draining bool

	// mu guards what is published, and closed.
	mu      sync.Mutex
	pub     *netstack.Publisher
	ports   map[guestspec.Listener]bool
	refused map[guestspec.Listener]bool
	full    bool // the log said the cap was reached
	closed  bool
}

func newHostPorts(addrs []netip.Addr, target *netstack.Stack, logf func(string, ...any)) *hostPorts {
	return &hostPorts{addrs: addrs, target: target, logf: logf, warnf: logf, ports: map[guestspec.Listener]bool{}, refused: map[guestspec.Listener]bool{}}
}

// deliver takes a change init sent; it is called on the console's output
// goroutine, and does not wait.
func (h *hostPorts) deliver(c *guestspec.ListenChange) {
	h.qmu.Lock()
	defer h.qmu.Unlock()
	h.queue = append(h.queue, c)
	if !h.draining {
		h.draining = true
		go h.drain()
	}
}

func (h *hostPorts) drain() {
	for {
		h.qmu.Lock()
		if len(h.queue) == 0 {
			h.draining = false
			h.qmu.Unlock()
			return
		}
		c := h.queue[0]
		h.queue = h.queue[1:]
		h.qmu.Unlock()
		h.apply(c)
	}
}

func (h *hostPorts) apply(c *guestspec.ListenChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for _, l := range c.Remove {
		delete(h.refused, l)
		if !h.ports[l] {
			continue
		}
		delete(h.ports, l)
		h.pub.Remove(l.Port, l.Proto)
		h.logf("host network: withdrew %s", listenerName(l))
	}
	for _, l := range c.Add {
		if h.ports[l] || h.refused[l] || l.Port == 0 || l.Proto != "tcp" && l.Proto != "udp" {
			continue
		}
		if len(h.ports) >= maxHostPorts {
			h.refused[l] = true
			if !h.full {
				h.full = true
				h.warnf("host network: %s stays the container's own, as do others after it: the container has %d ports published, as many as it can", listenerName(l), maxHostPorts)
			}
			continue
		}
		if h.addrs == nil {
			addrs, err := netstack.DefaultPublishAddresses()
			if err != nil {
				h.warnf("host network: %v", err)
				return
			}
			h.addrs = addrs
		}
		if h.pub == nil {
			pub, err := netstack.Publish(nil, h.logf)
			if err != nil {
				h.warnf("host network: %v", err)
				return
			}
			pub.SetTarget(h.target)
			h.pub = pub
		}
		var ps []netstack.Port
		for _, a := range h.addrs {
			p := netstack.Port{Host: netip.AddrPortFrom(a, l.Port), Guest: l.Port}
			if l.Proto == "udp" {
				p.Proto = "udp"
			}
			ps = append(ps, p)
		}
		if _, err := h.pub.Add(ps); err != nil {
			h.refused[l] = true
			h.warnf("host network: %s stays the container's own: %v", listenerName(l), err)
			continue
		}
		h.ports[l] = true
		h.logf("host network: published %s on %s", listenerName(l), addrList(h.addrs))
	}
	if len(h.ports) < maxHostPorts {
		h.full = false
	}
}

// published are the ports published now, in order.
func (h *hostPorts) published() []guestspec.Listener {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ls []guestspec.Listener
	for l := range h.ports {
		ls = append(ls, l)
	}
	sortListeners(ls)
	return ls
}

// close withdraws every port, once the guest has stopped.
func (h *hostPorts) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	h.pub.Close()
}

func sortListeners(ls []guestspec.Listener) {
	slices.SortFunc(ls, func(a, b guestspec.Listener) int {
		return cmp.Or(strings.Compare(a.Proto, b.Proto), cmp.Compare(a.Port, b.Port))
	})
}

func listenerName(l guestspec.Listener) string { return fmt.Sprintf("port %d/%s", l.Port, l.Proto) }

func addrList(as []netip.Addr) string {
	var s []string
	for _, a := range as {
		s = append(s, a.String())
	}
	return strings.Join(s, " and ")
}
