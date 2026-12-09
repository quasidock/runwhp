//go:build windows

package vmm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/netswitch"
	"github.com/quasidock/runwhp/internal/nettrace"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/virtio"
)

// guestNetwork is a guest's network: its network devices, each with the
// stack at the far end of its link and, on a user-defined network, the
// router that joins it to the other guests there, and what the guest is
// told of them.
type guestNetwork struct {
	// nics are the devices, in the order they are given to the guest.
	nics []*guestNIC
	// specs describe them to init; resolv and hostnameAddrs are its
	// /etc/resolv.conf and the addresses /etc/hosts gives the hostname.
	specs         []guestspec.Network
	resolv        *guestspec.Resolv
	hostnameAddrs []string

	// primary is the device whose stack publishes the container's ports,
	// and whose gateway is its default route: the first, or on
	// user-defined networks the first not internal; -1 for none.
	primary int

	// On user-defined networks: the address leases, the listener peers'
	// links arrive at, and its connections' goroutines.
	leases []*network.Lease
	ln     net.Listener
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// stopTrace ends RUNWHP_TRACE=net's sampling.
	stopTrace func()
}

// guestNIC is one network device and what serves it.
type guestNIC struct {
	dev    *virtio.Net
	stack  *netstack.Stack
	router *netswitch.Router  // nil on the default network
	sender *netswitch.Sender  // nil on the default network
	dir    *network.Directory // nil on the default network
}

// openNetwork sets up the network cfg asks for. With devices false, as
// for a guest serving a stopped container's files, it makes no devices,
// and tells init only what the container's /etc files say. The caller
// closes it once the guest has stopped.
func openNetwork(root string, cfg *container.Config, devices bool, logf func(string, ...any)) (*guestNetwork, error) {
	n := &guestNetwork{}
	switch {
	case !cfg.Network:
		return n, nil
	case len(cfg.Networks) > 0:
		if !devices {
			n.resolv = userResolv(root, cfg)
			return n, nil
		}
		if err := n.join(root, cfg, logf); err != nil {
			n.close(logf)
			return nil, err
		}
		n.trace(cfg)
		return n, nil
	}
	n.resolv = defaultResolv(cfg)
	if !devices {
		return n, nil
	}
	dev := &virtio.Net{MAC: netstack.GuestMAC, MTU: netstack.MTU, Timed: nettrace.On}
	stack, err := netstack.New(netstack.Config{
		Output:         dev.Deliver,
		GuestChecksums: dev.GuestChecksums,
		HostGateway:    cfg.HostGateway,
		Publish:        cfg.Publish,
		Refuse:         network.Open(root).Subnets(),
		Logf:           logf,
	})
	if err != nil {
		return nil, err
	}
	// The stack checks no checksums, so a frame's offload means nothing
	// to it.
	dev.RecvParts = func(parts [][]byte, _ virtio.Offload) { stack.InjectParts(parts) }
	n.nics = append(n.nics, &guestNIC{dev: dev, stack: stack})
	n.specs = append(n.specs, guestspec.Network{
		MAC:     net.HardwareAddr(netstack.GuestMAC[:]).String(),
		Address: netip.PrefixFrom(netstack.Guest, netstack.Subnet.Bits()).String(),
		Gateway: netstack.Gateway.String(),
		MTU:     netstack.MTU,
	})
	n.trace(cfg)
	return n, nil
}

// trace samples the devices', stacks' and links' counters, for
// RUNWHP_TRACE=net.
func (n *guestNetwork) trace(cfg *container.Config) {
	if !nettrace.On || len(n.nics) == 0 {
		return
	}
	nettrace.Logf("container %s %s: %d network devices", cfg.ID, cfg.Hostname, len(n.nics))
	n.stopTrace = nettrace.Sample(func() []string {
		var lines []string
		for i, nic := range n.nics {
			lines = append(lines, fmt.Sprintf("eth%d %s", i, nic.dev.TraceStats()), fmt.Sprintf("eth%d %s", i, nic.stack.TraceStats()))
			if nic.sender != nil {
				lines = append(lines, fmt.Sprintf("eth%d %s; %s", i, nic.sender.TraceStats(), nic.router.Stats()))
			}
		}
		return lines
	})
}

// defaultResolv is the resolv.conf of a container on the default network,
// as Docker writes one on its default bridge: --dns's servers, or the
// stack's, and --dns-search's and --dns-option's as given.
func defaultResolv(cfg *container.Config) *guestspec.Resolv {
	r := &guestspec.Resolv{Nameservers: cfg.DNS, Search: searchDomains(cfg), Options: cfg.DNSOptions}
	if len(r.Nameservers) == 0 {
		r.Nameservers = []string{netstack.DNS.String()}
	}
	return r
}

// userResolv is the resolv.conf of a container on user-defined networks,
// for a guest that has no network devices.
func userResolv(root string, cfg *container.Config) *guestspec.Resolv {
	nw, err := network.Open(root).Get(cfg.Networks[0].Network)
	if err != nil {
		return &guestspec.Resolv{Search: searchDomains(cfg), Options: userOptions(cfg)}
	}
	return userResolvFor(cfg, nw.Gateway)
}

// userResolvFor is the resolv.conf of a container whose primary network's
// gateway is gateway: the gateway answers DNS, for the names of every
// network the container is on, through init's embedded server at
// 127.0.0.11, as Docker's answers there, or asked directly should that
// server not start; --dns's servers are the embedded server's to ask, not
// the container's. Names are tried as given first, as Docker's ndots:0 has
// them, unless --dns-option says otherwise.
func userResolvFor(cfg *container.Config, gateway netip.Addr) *guestspec.Resolv {
	return &guestspec.Resolv{
		Nameservers: []string{gateway.String()},
		Embedded:    gateway.String(),
		Search:      searchDomains(cfg),
		Options:     userOptions(cfg),
	}
}

// dnsUpstream maps --dns's servers to where the host reaches them, for the
// embedded server, which asks them from the host, as Docker's asks from the
// daemon's namespace: a loopback address is the host's own; the gateway,
// the host's loopback through host-gateway; and an address on runwhp's
// networks, another container's, which the host cannot reach, is left out.
func dnsUpstream(cfg *container.Config, subnets []netip.Prefix, logf func(string, ...any)) []netip.AddrPort {
	var out []netip.AddrPort
	for _, s := range cfg.DNS {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			continue
		}
		onNetwork := netstack.Subnet.Contains(ip) || slices.ContainsFunc(subnets, func(p netip.Prefix) bool { return p.Contains(ip) })
		gateway := ip == netstack.Gateway || onNetwork && slices.ContainsFunc(subnets, func(p netip.Prefix) bool { return p.Addr().Next() == ip })
		switch {
		case gateway && cfg.HostGateway:
			ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		case gateway:
			logf("--dns %s: the host is closed to the container without --add-host NAME:host-gateway; not asked", s)
			continue
		case onNetwork:
			logf("--dns %s: an address on a network of runwhp's, which the embedded DNS server, on the host, cannot reach; not asked", s)
			continue
		}
		out = append(out, netip.AddrPortFrom(ip, 53))
	}
	return out
}

// searchDomains are --dns-search's domains, none if one is ".", as Docker
// takes it.
func searchDomains(cfg *container.Config) []string {
	if slices.Contains(cfg.DNSSearch, ".") {
		return nil
	}
	return cfg.DNSSearch
}

// userOptions are --dns-option's, then ndots:0 unless they set ndots, as
// Docker writes them on a user-defined network.
func userOptions(cfg *container.Config) []string {
	opts := slices.Clone(cfg.DNSOptions)
	if !slices.ContainsFunc(opts, func(o string) bool { return strings.HasPrefix(o, "ndots:") }) {
		opts = append(opts, "ndots:0")
	}
	return opts
}

// join leases the container an address on each of its networks, as its VM
// boots, and makes a device for each, with a stack for its gateway and a
// router for its peers.
func (n *guestNetwork) join(root string, cfg *container.Config, logf func(string, ...any)) error {
	st := network.Open(root)
	ln, pipe, err := network.Listen(root, cfg.ID)
	if err != nil {
		return fmt.Errorf("taking links from other containers: %w", err)
	}
	n.ln = ln
	var reqs []network.Request
	for _, a := range cfg.Networks {
		r := network.Request{Network: a.Network, Name: a.Name, Aliases: a.Aliases}
		if a.IPv4 != "" {
			if r.IP, err = netip.ParseAddr(a.IPv4); err != nil {
				return fmt.Errorf("network %s: bad address %q", a.Name, a.IPv4)
			}
		}
		reqs = append(reqs, r)
	}
	if n.leases, err = st.Join(cfg.ID, cfg.Hostname, pipe, reqs); err != nil {
		return fmt.Errorf("failed to set up container networking: %w", err)
	}

	refuse := st.Subnets()
	var dirs []netswitch.NameDirectory
	for _, l := range n.leases {
		d := st.Directory(l.Net, cfg.ID)
		d.Refresh()
		dirs = append(dirs, d)
		n.nics = append(n.nics, &guestNIC{dir: d})
	}
	n.primary = primaryLease(n.leases)
	names := &netswitch.Names{Networks: dirs, Next: net.DefaultResolver}
	switch {
	case n.primary < 0:
		// As Docker's embedded server forwards nothing for a container
		// whose networks are all internal.
		names.Next = nil
	case len(cfg.DNS) > 0:
		// As Docker's embedded server asks --dns's servers, from the
		// host, for names that are not containers'.
		names.Next = netstack.Upstream(dnsUpstream(cfg, refuse, logf), nil)
	}
	if n.primary < 0 && len(cfg.Publish) > 0 {
		logf("ports not published: the container's networks are all internal")
	}
	routers := map[string]*guestNIC{}
	ifaceNames := interfaceNames(n.leases)
	for i, l := range n.leases {
		nic := n.nics[i]
		var publish []netstack.Port
		if i == n.primary {
			publish = cfg.Publish
		}
		mtu := l.Net.MTU()
		nic.dev = &virtio.Net{MAC: l.MAC(), MTU: uint16(min(mtu, 65535)), Timed: nettrace.On}
		if nic.stack, err = netstack.New(netstack.Config{
			Output:         nic.dev.Deliver,
			GuestChecksums: nic.dev.GuestChecksums,
			Addresses:      l.Net.Addresses(l.IP),
			Refuse:         refuse,
			HostGateway:    cfg.HostGateway,
			Internal:       l.Net.Internal,
			MTU:            mtu,
			Publish:        publish,
			Resolver:       names,
			Logf:           logf,
		}); err != nil {
			return err
		}
		nic.sender = &netswitch.Sender{
			Hello:  netswitch.Hello{Network: l.Net.ID, From: cfg.ID, FromIP: l.IP.String()},
			Dial:   st.Dialer(l.Net.ID),
			Failed: nic.dir.Failed,
			Logf:   logf,
		}
		nic.router = &netswitch.Router{
			Self: l.Peer(), Gateway: l.Net.Gateway, GatewayMAC: netswitch.MAC(l.Net.Gateway),
			Local: nic.stack.Inject, LocalParts: nic.stack.InjectParts, Deliver: nic.dev.DeliverWith, Dir: nic.dir, Links: nic.sender,
			Isolated: l.Net.Isolated(),
		}
		nic.router.Start()
		nic.dev.RecvParts = nic.router.FromGuestParts
		routers[l.Net.ID] = nic

		spec := guestspec.Network{
			MAC:     netswitch.MACString(l.MAC()),
			Address: netip.PrefixFrom(l.IP, l.Net.Subnet.Bits()).String(),
			MTU:     mtu,
			Name:    ifaceNames[i],
		}
		if i == n.primary {
			spec.Gateway = l.Net.Gateway.String()
		}
		n.specs = append(n.specs, spec)
		n.hostnameAddrs = append(n.hostnameAddrs, l.IP.String())
		internal := ""
		if l.Net.Internal {
			internal = ", internal"
		}
		logf("network %s: %s, gateway %s%s", l.Net.Name, spec.Address, l.Net.Gateway, internal)
	}
	n.resolv = userResolvFor(cfg, n.leases[0].Net.Gateway)

	ctx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	accept := func(h netswitch.Hello) (*netswitch.Router, netswitch.Peer, error) {
		nic := routers[h.Network]
		if nic == nil || h.To != cfg.ID {
			return nil, netswitch.Peer{}, errors.New("not on that network")
		}
		from, err := netswitch.PeerFromHello(h)
		if err != nil {
			return nil, netswitch.Peer{}, err
		}
		// A link from a guest the directory does not know yet, as one just
		// booted: look again.
		p, ok := nic.dir.Lookup(from.IP)
		if !ok || p.Container != from.Container {
			nic.dir.Refresh()
			p, ok = nic.dir.Lookup(from.IP)
		}
		if !ok || p.Container != from.Container {
			return nil, netswitch.Peer{}, fmt.Errorf("%s is not on the network at %s", from.Container, from.IP)
		}
		return nic.router, from, nil
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.wg.Add(1)
			go func() {
				defer n.wg.Done()
				if err := netswitch.Serve(ctx, c, accept); err != nil {
					logf("link: %v", err)
				}
			}()
		}
	}()
	return nil
}

// interfaceNames are the names of a container's interfaces on its
// networks, as Docker numbers them, each prefix counting on its own: eth0,
// eth1, or foo0 for a network whose container_iface_prefix is foo. Those
// eth0 and on in their place are left empty, as init names them so anyway.
func interfaceNames(ls []*network.Lease) []string {
	names := make([]string, len(ls))
	next := map[string]int{}
	for i, l := range ls {
		p := l.Net.IfacePrefix()
		if name := fmt.Sprintf("%s%d", p, next[p]); name != fmt.Sprintf("eth%d", i) {
			names[i] = name
		}
		next[p]++
	}
	return names
}

// primaryLease is the index of the first lease on a network that is not
// internal, or -1, as Docker routes a container through the first network
// that reaches beyond its containers, and publishes its ports there.
func primaryLease(ls []*network.Lease) int {
	for i, l := range ls {
		if !l.Net.Internal {
			return i
		}
	}
	return -1
}

// devices are the network devices, for the VM.
func (n *guestNetwork) devices() []virtio.Device {
	var ds []virtio.Device
	for _, nic := range n.nics {
		ds = append(ds, nic.dev)
	}
	return ds
}

// published is what the primary device's stack publishes on the host, as
// bound; the others publish nothing.
func (n *guestNetwork) published() []netstack.Port {
	if n == nil || n.primary < 0 || n.primary >= len(n.nics) || n.nics[n.primary].stack == nil {
		return nil
	}
	return n.nics[n.primary].stack.Published()
}

// close stops taking links, closes the links and the stacks, logging what
// they did, and gives the leases back, once the guest has stopped.
func (n *guestNetwork) close(logf func(string, ...any)) {
	if n.ln != nil {
		n.ln.Close()
	}
	if n.cancel != nil {
		n.cancel()
	}
	n.wg.Wait()
	if n.stopTrace != nil {
		n.stopTrace()
	}
	for _, nic := range n.nics {
		if nic.sender != nil {
			nic.sender.Close()
			logf("%s", nic.sender.Stats())
		}
		if nic.router != nil {
			nic.router.Close()
			logf("%s", nic.router.Stats())
		}
		if nic.stack != nil {
			logf("%s", nic.stack.Stats())
			nic.stack.Close()
		}
		if nic.dir != nil {
			nic.dir.Close()
		}
	}
	for _, l := range n.leases {
		l.Release()
	}
}

// traffic is the bytes the guest has received and sent on all its devices.
func (n *guestNetwork) traffic() (rx, tx uint64) {
	if n == nil {
		return 0, 0
	}
	for _, nic := range n.nics {
		rx += nic.dev.RxBytes.Load()
		tx += nic.dev.TxBytes.Load()
	}
	return rx, tx
}
