//go:build windows

package vmm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/netswitch"
	"github.com/quasidock/runwhp/internal/nettrace"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
)

// guestNetwork is a guest's network: its network devices, each with the
// stack at the far end of its link and, on a user-defined network, the
// router that joins it to the other guests there, and what the guest is
// told of them. On user-defined networks the guest joins and leaves
// networks while it runs, as docker network connect and disconnect have it
// do.
type guestNetwork struct {
	// mu guards the devices and what describes them, which change as the
	// guest joins and leaves networks.
	mu sync.Mutex
	// nics are the devices: on user-defined networks, in their networks'
	// order, by name.
	nics []*guestNIC
	// specs describe them to init; resolv and hostnameAddrs are its
	// /etc/resolv.conf and the addresses /etc/hosts gives the hostname, as
	// the guest boots.
	specs         []guestspec.Network
	resolv        *guestspec.Resolv
	hostnameAddrs []string

	// primary is the device whose stack publishes the container's ports,
	// and whose gateway is its default route: the first, or on
	// user-defined networks the first not internal; -1 for none. On
	// user-defined networks the default routes are each family's own: see
	// gatewayLease.
	primary int

	// On user-defined networks: the address leases, each its device's, the
	// listener peers' links arrive at, and its connections' goroutines.
	leases []*network.Lease
	ln     net.Listener
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// user is what joining a network takes while the guest runs: set on
	// user-defined networks, for a guest with devices. pending is the device
	// of a network being joined, which peers can link to already.
	user    *userNetworks
	pending *guestNIC
	// closed is set once the guest has stopped.
	closed bool

	// stopTrace ends RUNWHP_TRACE=net's sampling.
	stopTrace func()

	// host, for a container on the host's network, publishes the ports
	// it listens on.
	host *hostPorts
}

// userNetworks is what a guest on user-defined networks needs to join
// another as it runs.
type userNetworks struct {
	st                 *network.Store
	id, hostname, pipe string
	hostGateway        bool
	publish            []netstack.Port
	// names answers the guest's DNS, at every network's gateway; next is
	// where it sends names that are not containers', while the container
	// has a network that reaches beyond them.
	names *netswitch.Names
	next  netstack.Resolver
	// pub serves the published ports, through the primary device's stack,
	// while there is one.
	pub  *netstack.Publisher
	logf func(string, ...any)
	// deferPorts, as a container is created, has a port another holds
	// wait for the start: deferred says one did, and none is published
	// yet. Compose's up makes a container that replaces another so, the
	// other still serving its ports.
	deferPorts, deferred bool
}

// guestNIC is one network device and what serves it.
type guestNIC struct {
	dev    *virtio.Net
	stack  *netstack.Stack
	router *netswitch.Router  // nil on the default network
	sender *netswitch.Sender  // nil on the default network
	dir    *network.Directory // nil on the default network
	// name is the interface's name in the guest, and net the ID of its
	// network, on a user-defined one.
	name, net string
	// dnsLinks are the container's --links on the network, as
	// netswitch.Linked takes them.
	dnsLinks map[string]string
	// links ends the links peers made to the device, once it goes.
	links       context.Context
	cancelLinks context.CancelFunc
}

// close closes what serves the device, logging what it did.
func (nic *guestNIC) close(logf func(string, ...any)) {
	if nic.cancelLinks != nil {
		nic.cancelLinks()
	}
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

// openNetwork sets up the network cfg asks for. With devices false, as
// for a guest serving a stopped container's files, it makes no devices,
// and tells init only what the container's /etc files say. The caller
// closes it once the guest has stopped.
func openNetwork(root string, cfg *container.Config, devices, deferPorts bool, logf func(string, ...any)) (*guestNetwork, error) {
	n := &guestNetwork{}
	switch {
	case !cfg.Network:
		return n, nil
	case len(cfg.Networks) > 0:
		if !devices {
			n.resolv = userResolv(root, cfg)
			return n, nil
		}
		if err := n.join(root, cfg, deferPorts, logf); err != nil {
			n.close(logf)
			return nil, err
		}
		n.trace(cfg)
		return n, nil
	}
	n.resolv = defaultResolv(cfg)
	if cfg.HostNetwork() {
		// Docker's hosts file, with the hostname, the host's, at
		// 127.0.1.1, which is the container's own, or the host's.
		n.hostnameAddrs = []string{hostNetworkHostnameAddr}
	}
	if !devices {
		return n, nil
	}
	mac := cfg.DefaultNetworkMAC()
	dev := &virtio.Net{MAC: mac, MTU: netstack.MTU, Timed: nettrace.On}
	sc := netstack.Config{
		Output:         dev.Deliver,
		GuestChecksums: dev.GuestChecksums,
		HostGateway:    cfg.HostGateway,
		Publish:        cfg.Publish,
		Refuse:         network.Open(root).Subnets(),
		Logf:           logf,
	}
	var hostAddrs []netip.Addr
	if cfg.HostNetwork() {
		// The guest's loopback reaches the host's through the gateway,
		// and the ports it listens on are published as it does. The
		// default addresses wait for the first port: their IPv6 probe
		// opens the process's first socket, a millisecond of the boot.
		if strings.TrimSpace(os.Getenv(netstack.PublishAddressEnv)) != "" {
			var err error
			if hostAddrs, err = netstack.DefaultPublishAddresses(); err != nil {
				return nil, err
			}
		}
		sc.HostGateway, sc.Publish = true, nil
	}
	stack, err := netstack.New(sc)
	if err != nil {
		return nil, err
	}
	if cfg.HostNetwork() {
		n.host = newHostPorts(hostAddrs, stack, logf)
	}
	// The stack checks no checksums, so a frame's offload means nothing
	// to it.
	dev.RecvParts = func(parts [][]byte, _ virtio.Offload) { stack.InjectParts(parts) }
	n.nics = append(n.nics, &guestNIC{dev: dev, stack: stack})
	n.specs = append(n.specs, guestspec.Network{
		MAC:     net.HardwareAddr(mac[:]).String(),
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
		n.mu.Lock()
		nics := slices.Clone(n.nics)
		n.mu.Unlock()
		var lines []string
		for i, nic := range nics {
			name := nic.name
			if name == "" {
				name = fmt.Sprintf("eth%d", i)
			}
			lines = append(lines, fmt.Sprintf("%s %s", name, nic.dev.TraceStats()), fmt.Sprintf("%s %s", name, nic.stack.TraceStats()))
			if nic.sender != nil {
				lines = append(lines, fmt.Sprintf("%s %s; %s", name, nic.sender.TraceStats(), nic.router.Stats()))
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
	return userResolvFor(cfg, dnsAddr(nw))
}

// dnsAddr is where a guest asks network nw's gateway for DNS: its IPv4
// address, or on a network without IPv4 its IPv6 one.
func dnsAddr(nw *network.Network) netip.Addr {
	if nw.HasIPv4() {
		return nw.Gateway
	}
	return nw.Gateway6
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
// daemon's namespace: a loopback address, 127.0.0.1 or ::1, is the host's
// own; the gateway, IPv4's or IPv6's, the host's loopback of its family
// through host-gateway; and an address on runwhp's networks, another
// container's, which the host cannot reach, is left out.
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
		case gateway && cfg.HostGateway && ip.Is6():
			ip = netip.IPv6Loopback()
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
func (n *guestNetwork) join(root string, cfg *container.Config, deferPorts bool, logf func(string, ...any)) error {
	st := network.Open(root)
	ln, pipe, err := network.Listen(root, cfg.ID)
	if err != nil {
		return fmt.Errorf("taking links from other containers: %w", err)
	}
	n.ln = ln
	u := &userNetworks{st: st, id: cfg.ID, hostname: cfg.Hostname, pipe: pipe, hostGateway: cfg.HostGateway,
		publish: cfg.Publish, names: &netswitch.Names{}, next: net.DefaultResolver, logf: logf, deferPorts: deferPorts}
	n.user = u
	var reqs []network.Request
	for _, a := range cfg.Networks {
		r, err := request(a)
		if err != nil {
			return err
		}
		reqs = append(reqs, r)
	}
	if n.leases, err = st.Join(cfg.ID, cfg.Hostname, pipe, reqs); err != nil {
		return fmt.Errorf("failed to set up container networking: %w", err)
	}

	refuse := st.Subnets()
	if len(cfg.DNS) > 0 {
		// As Docker's embedded server asks --dns's servers, from the host,
		// for names that are not containers'.
		u.next = netstack.Upstream(dnsUpstream(cfg, refuse, logf), nil)
	}
	ifaceNames := interfaceNames(n.leases)
	for i, l := range n.leases {
		name := ifaceNames[i]
		if name == "" {
			name = fmt.Sprintf("eth%d", i)
		}
		nic, spec, err := n.newNIC(l, name, refuse)
		if err != nil {
			return err
		}
		for _, a := range cfg.Networks {
			if a.Network == l.Net.ID {
				nic.dnsLinks = netswitch.LinkMap(a.Links)
			}
		}
		spec.Name = ifaceNames[i]
		n.nics = append(n.nics, nic)
		n.specs = append(n.specs, spec)
	}
	n.hostnameAddrs = hostnameAddrs(n.leases)
	n.primary = primaryLease(n.leases)
	n.setGateways()
	if n.primary < 0 && len(cfg.Publish) > 0 {
		logf("ports not published: the container's networks are all internal")
	}
	if err := n.retarget(); err != nil {
		return err
	}
	n.resolv = userResolvFor(cfg, dnsAddr(n.leases[0].Net))

	ctx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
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
				var stop func() bool
				accept := func(h netswitch.Hello) (*netswitch.Router, netswitch.Peer, error) {
					nic, from, err := n.acceptLink(h)
					if err != nil {
						return nil, netswitch.Peer{}, err
					}
					// The link ends as the device goes.
					stop = context.AfterFunc(nic.links, func() { c.Close() })
					return nic.router, from, nil
				}
				if err := netswitch.Serve(ctx, c, accept); err != nil {
					logf("link: %v", err)
				}
				if stop != nil {
					stop()
				}
			}()
		}
	}()
	return nil
}

// request is what the guest asks of a network for attachment a.
func request(a container.Attachment) (network.Request, error) {
	r := network.Request{Network: a.Network, Name: a.Name, Aliases: a.Aliases}
	if a.MAC != "" {
		hw, err := net.ParseMAC(a.MAC)
		if err != nil || len(hw) != 6 {
			return r, fmt.Errorf("network %s: bad MAC address %q", a.Name, a.MAC)
		}
		r.MAC = [6]byte(hw)
	}
	if a.IPv4 != "" {
		ip, err := netip.ParseAddr(a.IPv4)
		if err != nil || !ip.Is4() {
			return r, fmt.Errorf("network %s: bad address %q", a.Name, a.IPv4)
		}
		r.IP = ip
	}
	if a.IPv6 != "" {
		ip, err := netip.ParseAddr(a.IPv6)
		if err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" {
			return r, fmt.Errorf("network %s: bad address %q", a.Name, a.IPv6)
		}
		r.IP6 = ip
	}
	return r, nil
}

// hostnameAddrs are the addresses /etc/hosts gives the hostname: each
// network's, IPv4's then IPv6's, as Docker lists them.
func hostnameAddrs(ls []*network.Lease) []string {
	var out []string
	for _, l := range ls {
		for _, a := range []netip.Addr{l.IP, l.IPv6} {
			if a.IsValid() {
				out = append(out, a.String())
			}
		}
	}
	return out
}

// newNIC makes the device for lease l, whose interface the guest is to
// call name, with a stack for its gateway, which refuses the subnets in
// refuse, and a router for its peers; and its spec, but for its gateway.
func (n *guestNetwork) newNIC(l *network.Lease, name string, refuse []netip.Prefix) (*guestNIC, guestspec.Network, error) {
	u := n.user
	d := u.st.Directory(l.Net, u.id)
	d.Refresh()
	nic := &guestNIC{dir: d, name: name, net: l.Net.ID}
	mtu := l.Net.MTU()
	nic.dev = &virtio.Net{MAC: l.MAC(), MTU: uint16(min(mtu, 65535)), Timed: nettrace.On}
	stack, err := netstack.New(netstack.Config{
		Output:         nic.dev.Deliver,
		GuestChecksums: nic.dev.GuestChecksums,
		Addresses:      l.Net.Addresses(l.IP, l.IPv6),
		Refuse:         refuse,
		HostGateway:    u.hostGateway,
		Internal:       l.Net.Internal,
		MTU:            mtu,
		Resolver:       u.names,
		AAAA:           true, // the names' to answer: see retarget
		Logf:           u.logf,
	})
	if err != nil {
		d.Close()
		return nil, guestspec.Network{}, err
	}
	nic.stack = stack
	nic.sender = &netswitch.Sender{
		Hello:  netswitch.HelloFrom(l.Net.ID, l.Peer(), ""),
		Dial:   u.st.Dialer(l.Net.ID),
		Failed: d.Failed,
		Logf:   u.logf,
	}
	nic.router = &netswitch.Router{
		Self: l.Peer(), Gateway: l.Net.Gateway, Gateway6: l.Net.Gateway6, GatewayMAC: l.Net.GatewayMAC(),
		Local: stack.Inject, LocalParts: stack.InjectParts, Deliver: nic.dev.DeliverWith, Dir: d, Links: nic.sender,
		Isolated: l.Net.Isolated(),
	}
	nic.router.Start()
	nic.dev.RecvParts = nic.router.FromGuestParts
	nic.links, nic.cancelLinks = context.WithCancel(context.Background())
	spec := guestspec.Network{
		MAC:  netswitch.MACString(l.MAC()),
		MTU:  mtu,
		Name: name,
	}
	var addrs, gateways []string
	if l.IP.IsValid() {
		spec.Address = netip.PrefixFrom(l.IP, l.Net.Subnet.Bits()).String()
		addrs, gateways = append(addrs, spec.Address), append(gateways, l.Net.Gateway.String())
	}
	if l.IPv6.IsValid() {
		spec.Address6 = netip.PrefixFrom(l.IPv6, l.Net.Subnet6.Bits()).String()
		addrs, gateways = append(addrs, spec.Address6), append(gateways, l.Net.Gateway6.String())
	}
	internal := ""
	if l.Net.Internal {
		internal = ", internal"
	}
	u.logf("network %s: %s, gateway %s%s", l.Net.Name, strings.Join(addrs, " "), strings.Join(gateways, " "), internal)
	return nic, spec, nil
}

// acceptLink finds the device a peer's link is for, and checks the peer is
// on its network.
func (n *guestNetwork) acceptLink(h netswitch.Hello) (*guestNIC, netswitch.Peer, error) {
	n.mu.Lock()
	var nic *guestNIC
	if i := n.lease(h.Network); i >= 0 {
		nic = n.nics[i]
	} else if n.pending != nil && n.pending.net == h.Network {
		nic = n.pending
	}
	n.mu.Unlock()
	if nic == nil || h.To != n.user.id {
		return nil, netswitch.Peer{}, errors.New("not on that network")
	}
	from, err := netswitch.PeerFromHello(h)
	if err != nil {
		return nil, netswitch.Peer{}, err
	}
	// A link from a guest the directory does not know yet, as one just
	// booted: look again.
	p, ok := nic.dir.Lookup(from.Addr())
	if !ok || p != from {
		nic.dir.Refresh()
		p, ok = nic.dir.Lookup(from.Addr())
	}
	if !ok || p != from {
		return nil, netswitch.Peer{}, fmt.Errorf("%s is not on the network at %s", from.Container, from.Addr())
	}
	return nic, from, nil
}

// lease is the index of the lease, and device, on the network with the ID
// id, or -1. n.mu is held.
func (n *guestNetwork) lease(id string) int {
	return slices.IndexFunc(n.leases, func(l *network.Lease) bool { return l.Net.ID == id })
}

// retarget has the published ports and the DNS follow the devices: the
// ports reach the guest through the primary device's stack, and names that
// are not containers' are asked beyond them only while there is one, as
// Docker's embedded server forwards nothing for a container whose networks
// are all internal. n.mu is held, or the guest has not booted.
func (n *guestNetwork) retarget() error {
	u := n.user
	dirs := make([]netswitch.NameDirectory, len(n.nics))
	for i, nic := range n.nics {
		dirs[i] = nic.dir
		if nic.dnsLinks != nil {
			dirs[i] = netswitch.Linked{NameDirectory: nic.dir, Links: nic.dnsLinks}
		}
	}
	var next netstack.Resolver
	if n.primary >= 0 {
		// IPv6 addresses beyond the networks only for a guest that
		// reaches them, through a network with IPv6, and while the host
		// does.
		v6 := gatewayLease(n.leases, true) >= 0
		next = netstack.IPv6Gate(u.next, func() bool { return v6 && hostHasIPv6() })
	}
	u.names.Set(dirs, next)
	if n.primary < 0 {
		// Published again, as Docker publishes them, once the container
		// joins a network that reaches beyond it.
		u.pub.Close()
		u.pub = nil
		return nil
	}
	if u.pub == nil && len(u.publish) > 0 && !u.deferred {
		pub, err := netstack.Publish(u.publish, u.logf)
		if err != nil && u.deferPorts && errors.Is(err, windows.WSAEADDRINUSE) {
			u.logf("ports wait for the start: %v", err)
			u.deferred = true
			return nil
		}
		if err != nil {
			return err
		}
		u.pub = pub
	}
	if u.pub != nil {
		u.pub.SetTarget(n.nics[n.primary].stack)
	}
	return nil
}

// A devicePlugger puts devices on the running guest's PCI bus and takes
// them off: a vm.Probe.
type devicePlugger interface {
	AddDevice(virtio.Device) (vm.PCIAddress, error)
	RemoveDevice(vm.PCIAddress) error
	Address(virtio.Device) (vm.PCIAddress, bool)
}

// A networkAsker asks init for a change to the guest's networks and waits
// for its answer.
type networkAsker func(context.Context, *guestspec.NetworkChange) (*guestspec.NetworkChange, error)

var (
	// errNoLiveNetworks refuses a change to the networks of a guest that
	// booted with none, or on the default network.
	errNoLiveNetworks = errors.New("the container started with no user-defined network; restart it to change its networks")
	errNetworkStopped = errors.New("the container is being stopped; try again")
)

// hostHasIPv6 is netstack.HostHasIPv6; tests replace it.
var hostHasIPv6 = netstack.HostHasIPv6

// change is what init is told, besides the device, as the guest's networks
// become after: where the default routes now go, if either moves, and
// where the embedded DNS server asks, if that moves. n.mu is held.
func (n *guestNetwork) change(after []*network.Lease) *guestspec.NetworkChange {
	c := &guestspec.NetworkChange{}
	if r := routes(after); r != routes(n.leases) {
		c.Route = &r
	}
	if len(after) > 0 && (len(n.leases) == 0 || after[0] != n.leases[0]) {
		c.Embedded = dnsAddr(after[0].Net).String()
	}
	return c
}

// routes are the default routes of a guest on the networks of ls: each
// family's through the gateway of the first network that has it and is
// not internal.
func routes(ls []*network.Lease) guestspec.Route {
	var r guestspec.Route
	if i := gatewayLease(ls, false); i >= 0 {
		r.MAC, r.Gateway = netswitch.MACString(ls[i].MAC()), ls[i].Net.Gateway.String()
	}
	if i := gatewayLease(ls, true); i >= 0 {
		r.MAC6, r.Gateway6 = netswitch.MACString(ls[i].MAC()), ls[i].Net.Gateway6.String()
	}
	return r
}

// connect joins the running guest to the network a is for, as docker
// network connect does: it leases an address there, puts a device for it on
// the guest's bus and has init bring up its interface, named as Docker
// names it, the lowest free with the network's prefix. The default route
// and the published ports move to it if it now comes first. Should a step
// fail, what came before it is undone; a device the guest may still hold
// is left on its bus, unused.
func (n *guestNetwork) connect(ctx context.Context, a container.Attachment, plug devicePlugger, ask networkAsker) error {
	r, err := request(a)
	if err != nil {
		return err
	}
	n.mu.Lock()
	u := n.user
	switch {
	case n.closed:
		n.mu.Unlock()
		return errNetworkStopped
	case u == nil:
		n.mu.Unlock()
		return errNoLiveNetworks
	}
	ls, err := u.st.Join(u.id, u.hostname, u.pipe, []network.Request{r})
	if err != nil {
		n.mu.Unlock()
		return err
	}
	l := ls[0]
	used := make([]string, len(n.nics))
	for i, nic := range n.nics {
		used[i] = nic.name
	}
	nic, spec, err := n.newNIC(l, nextInterface(l.Net.IfacePrefix(), used), u.st.Subnets())
	if err != nil {
		n.mu.Unlock()
		l.Release()
		return err
	}
	nic.dnsLinks = netswitch.LinkMap(a.Links)
	n.pending = nic
	after := insertLease(n.leases, l)
	change := n.change(after)
	n.mu.Unlock()

	undo := func(err error) error {
		n.mu.Lock()
		n.pending = nil
		n.mu.Unlock()
		nic.close(u.logf)
		l.Release()
		return err
	}
	addr, err := plug.AddDevice(nic.dev)
	if err != nil {
		return undo(fmt.Errorf("adding a network device for network %s: %w", a.Name, err))
	}
	spec.PCI = addr.String()
	change.Add = &spec
	reply, err := ask(ctx, change)
	if err == nil && reply.Error != "" {
		err = errors.New(reply.Error)
	}
	if err != nil {
		if reply != nil && !reply.Present {
			if err := plug.RemoveDevice(addr); err != nil {
				u.logf("network %s: removing the device at %s: %v", a.Name, addr, err)
			}
		} else {
			// The guest's driver may hold it: it stays, unused.
			u.logf("network %s: the device at %s stays on the guest's bus, unused", a.Name, addr)
		}
		return undo(fmt.Errorf("connecting to network %s: %w", a.Name, err))
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	n.pending = nil
	if n.closed {
		nic.close(u.logf)
		l.Release()
		return errNetworkStopped
	}
	if reply.Name != "" {
		nic.name = reply.Name
	}
	i := slices.Index(after, l)
	n.leases = after
	n.nics = slices.Insert(n.nics, i, nic)
	n.specs = slices.Insert(n.specs, i, spec)
	n.hostnameAddrs = hostnameAddrs(n.leases)
	n.settle()
	return nil
}

// disconnect takes the running guest off the network with the ID id,
// called name, as docker network disconnect does: init moves the default
// route off its interface, if it is there, and has the kernel let go of
// its device, which then leaves the bus, and the lease is given back.
// Should init fail, nothing changes.
func (n *guestNetwork) disconnect(ctx context.Context, id, name string, plug devicePlugger, ask networkAsker) error {
	n.mu.Lock()
	u := n.user
	switch {
	case n.closed:
		n.mu.Unlock()
		return errNetworkStopped
	case u == nil:
		n.mu.Unlock()
		return errNoLiveNetworks
	}
	i := n.lease(id)
	if i < 0 {
		n.mu.Unlock()
		return fmt.Errorf("container %s is not connected to network %s", u.id, name)
	}
	nic, l, spec := n.nics[i], n.leases[i], n.specs[i]
	change := n.change(slices.Delete(slices.Clone(n.leases), i, i+1))
	n.mu.Unlock()

	addr, ok := plug.Address(nic.dev)
	if !ok {
		return fmt.Errorf("disconnecting from network %s: its device is not on the guest's bus", name)
	}
	spec.PCI = addr.String()
	change.Remove = &spec
	reply, err := ask(ctx, change)
	if err == nil && reply.Error != "" {
		if reply.Present {
			err = errors.New(reply.Error)
		} else {
			u.logf("network %s: %s", name, reply.Error)
		}
	}
	if err != nil {
		return fmt.Errorf("disconnecting from network %s: %w", name, err)
	}
	if err := plug.RemoveDevice(addr); err != nil {
		u.logf("network %s: removing the device at %s: %v", name, addr, err)
	}

	n.mu.Lock()
	if n.closed {
		// close closes the device and gives the lease back.
		n.mu.Unlock()
		return nil
	}
	if i = slices.Index(n.nics, nic); i >= 0 {
		n.leases = slices.Delete(n.leases, i, i+1)
		n.nics = slices.Delete(n.nics, i, i+1)
		n.specs = slices.Delete(n.specs, i, i+1)
		n.hostnameAddrs = hostnameAddrs(n.leases)
	}
	n.settle()
	n.mu.Unlock()
	nic.close(u.logf)
	l.Release()
	return nil
}

// settle finds the primary device again after a change, and has the specs,
// the ports and the DNS follow it. n.mu is held.
func (n *guestNetwork) settle() {
	n.primary = primaryLease(n.leases)
	n.setGateways()
	if err := n.retarget(); err != nil {
		n.user.logf("ports not published: %v", err)
	}
}

// setGateways has the specs name each family's default gateway, on its
// device. n.mu is held.
func (n *guestNetwork) setGateways() {
	g4, g6 := gatewayLease(n.leases, false), gatewayLease(n.leases, true)
	for i := range n.specs {
		n.specs[i].Gateway, n.specs[i].Gateway6 = "", ""
		if i == g4 {
			n.specs[i].Gateway = n.leases[i].Net.Gateway.String()
		}
		if i == g6 {
			n.specs[i].Gateway6 = n.leases[i].Net.Gateway6.String()
		}
	}
}

// insertLease is ls with l among them, in their networks' order, by name.
func insertLease(ls []*network.Lease, l *network.Lease) []*network.Lease {
	i, _ := slices.BinarySearchFunc(ls, l, func(a, b *network.Lease) int { return strings.Compare(a.Net.Name, b.Net.Name) })
	return slices.Insert(slices.Clone(ls), i, l)
}

// nextInterface is the name Docker gives the interface of a network a
// running container joins: the lowest with prefix that is free.
func nextInterface(prefix string, used []string) string {
	for i := 0; ; i++ {
		if name := fmt.Sprintf("%s%d", prefix, i); !slices.Contains(used, name) {
			return name
		}
	}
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

// gatewayLease is the index of the first lease on a network that is not
// internal and has IPv6, or IPv4, as v6 says, or -1: each family's default
// route goes through its own, as Docker picks each family's gateway.
func gatewayLease(ls []*network.Lease, v6 bool) int {
	for i, l := range ls {
		if !l.Net.Internal && (v6 && l.Net.IPv6 || !v6 && l.Net.HasIPv4()) {
			return i
		}
	}
	return -1
}

// devices are the network devices the guest boots with, for the VM.
func (n *guestNetwork) devices() []virtio.Device {
	n.mu.Lock()
	defer n.mu.Unlock()
	var ds []virtio.Device
	for _, nic := range n.nics {
		ds = append(ds, nic.dev)
	}
	return ds
}

// published is what the container publishes on the host, as bound: on
// user-defined networks, while one reaches beyond its containers; on the
// default network, through its device's stack.
// publishDeferred publishes the ports that waited for the start, if any
// did, and reports whether it did.
func (n *guestNetwork) publishDeferred() (bool, error) {
	if n == nil {
		return false, nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	u := n.user
	if u == nil || !u.deferred {
		return false, nil
	}
	u.deferred, u.deferPorts = false, false
	if err := n.retarget(); err != nil {
		u.deferred, u.deferPorts = true, true
		return false, err
	}
	return true, nil
}

func (n *guestNetwork) published() []netstack.Port {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.user != nil {
		return n.user.pub.Ports()
	}
	if n.primary < 0 || n.primary >= len(n.nics) || n.nics[n.primary].stack == nil {
		return nil
	}
	return n.nics[n.primary].stack.Published()
}

// close stops taking links, closes the links and the stacks, logging what
// they did, and gives the leases back, once the guest has stopped. A change
// under way finds it closed, and makes no more.
func (n *guestNetwork) close(logf func(string, ...any)) {
	n.mu.Lock()
	n.closed = true
	n.mu.Unlock()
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
	if n.user != nil {
		n.user.pub.Close()
	}
	if n.host != nil {
		n.host.close()
	}
	for _, nic := range n.nics {
		nic.close(logf)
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
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, nic := range n.nics {
		rx += nic.dev.RxBytes.Load()
		tx += nic.dev.TxBytes.Load()
	}
	return rx, tx
}
