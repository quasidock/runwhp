//go:build windows

package main

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/network"
)

// networkOptions is what the network flags ask for.
type networkOptions struct {
	enabled     bool
	mode        string                 // as Config.NetworkMode keeps it
	networks    []container.Attachment // user-defined ones, by name
	publish     []netstack.Port
	hosts       []string // /etc/hosts lines
	hostGateway bool
	dns         dnsOptions
	// publishAddrs are where ports published without an address listen.
	publishAddrs []netip.Addr
	// mac is --mac-address on runwhp's default network.
	mac string
	// hostname, for a container that shares another's network, is that
	// one's, and for one on the host's network the host's.
	hostname string
	// warnings are Docker's, for its client to print; expose are ports
	// the container says it listens on, which -p named but does not
	// publish, as on the host's network.
	warnings []string
	expose   []string
}

// dnsOptions are --dns, --dns-search and --dns-option's, checked.
type dnsOptions struct {
	servers, search, options []string
}

func (d dnsOptions) given() bool {
	return len(d.servers) > 0 || len(d.search) > 0 || len(d.options) > 0
}

// networkFlags are run's network flags: --network, repeatable, which takes
// a network's name or Docker's NAME=VALUE,... form, and --network-alias,
// --ip and --ip6, which go with the first network named, as Docker's do.
type networkFlags struct {
	modes, aliases, links, publish, addHosts, expose []string
	dns, dnsSearch, dnsOptions                       []string
	ip, ip6, mac                                     string
	publishAll                                       bool
}

// networkRequest is what a container asks of the network, before the
// networks it names are looked up: run's network flags parsed, or a compose
// service's networks and ports.
type networkRequest struct {
	// attach are the networks by name, the first being the one --network
	// named first; empty means the default network.
	attach      []networkWant
	publish     []netstack.Port
	hosts       []string // /etc/hosts lines
	hostGateway bool     // a hosts line names host-gateway
	// expose are ports the container listens on, "80/tcp", beyond its
	// image's; publishAll publishes every exposed TCP port on a random
	// host port, as -P does.
	expose     []string
	publishAll bool
	dns        dnsOptions
}

// sharesNetwork reports whether the container is to share another's
// network, with --network container:NAME.
func (r networkRequest) sharesNetwork() bool {
	for _, w := range r.attach {
		if strings.HasPrefix(w.name, container.NetworkContainerPrefix) {
			return true
		}
	}
	return false
}

// networkWant is one network a container joins, with its aliases and
// addresses there, IPv4 and IPv6.
type networkWant struct {
	name, ip, ip6 string
	aliases       []string
	links         []string // NAME:ALIAS
	mac           string   // as parseMACAddress gives it
}

// address reports whether the container asks for an address of its own on
// the network.
func (w networkWant) address() bool {
	return w.ip != "" || w.ip6 != ""
}

// parseNetworkFlags checks the network flags together, resolving the
// networks they name in the store at root.
func parseNetworkFlags(root string, f networkFlags) (networkOptions, error) {
	r, err := parseNetworkRequest(f)
	if err != nil {
		return networkOptions{}, err
	}
	return planNetwork(root, r)
}

// parseNetworkRequest reads the network flags, naming no network that
// must exist yet.
func parseNetworkRequest(f networkFlags) (networkRequest, error) {
	var r networkRequest
	var err error
	for i, m := range f.modes {
		w := networkWant{name: m}
		if strings.Contains(m, "=") {
			w.name = ""
			for _, kv := range strings.Split(m, ",") {
				k, v, _ := strings.Cut(kv, "=")
				switch k {
				case "name":
					w.name = v
				case "alias":
					w.aliases = append(w.aliases, v)
				case "ip":
					w.ip = v
				case "ip6":
					w.ip6 = v
				case "link":
					l, err := parseLink(v)
					if err != nil {
						return r, err
					}
					if !slices.Contains(w.links, l) {
						w.links = append(w.links, l)
					}
				case "mac-address":
					if w.mac, err = parseMACAddress(v); err != nil {
						return r, err
					}
				case "driver-opt", "link-local-ip", "gw-priority":
					return r, fmt.Errorf("--network %s: %s is not supported", m, k)
				default:
					return r, fmt.Errorf("--network %s: unknown option %q", m, k)
				}
			}
			if w.name == "" {
				return r, fmt.Errorf("--network %s: no name given", m)
			}
		}
		if i == 0 {
			if len(f.aliases) > 0 && len(w.aliases) > 0 || f.ip != "" && w.ip != "" {
				return r, errors.New("conflicting options: cannot specify both --network-alias or --ip and per-network ones")
			}
			if f.ip6 != "" && w.ip6 != "" {
				return r, errors.New("conflicting options: cannot specify both --ip6 and per-network IPv6 address")
			}
			if f.mac != "" {
				if w.mac != "" {
					return r, errors.New("conflicting options: cannot specify both --mac-address and per-network MAC address")
				}
				if w.mac, err = parseMACAddress(f.mac); err != nil {
					return r, err
				}
			}
			w.aliases = append(w.aliases, f.aliases...)
			for _, v := range f.links {
				l, err := parseLink(v)
				if err != nil {
					return r, err
				}
				if !slices.Contains(w.links, l) {
					w.links = append(w.links, l)
				}
			}
			if w.ip == "" {
				w.ip = f.ip
			}
			if w.ip6 == "" {
				w.ip6 = f.ip6
			}
		}
		r.attach = append(r.attach, w)
	}
	if len(f.modes) == 0 && (len(f.aliases) > 0 || len(f.links) > 0 || f.ip != "" || f.ip6 != "" || f.mac != "") {
		// They go with the default network, which refuses all but a MAC
		// below.
		w := networkWant{name: network.User, aliases: f.aliases, links: f.links, ip: f.ip, ip6: f.ip6}
		if f.mac != "" {
			if w.mac, err = parseMACAddress(f.mac); err != nil {
				return r, err
			}
		}
		r.attach = []networkWant{w}
	}
	for _, s := range f.publish {
		p, err := parsePublish(s)
		if err != nil {
			return r, err
		}
		r.publish = append(r.publish, p)
	}
	for _, s := range f.expose {
		ps, err := parseExpose(s)
		if err != nil {
			return r, err
		}
		r.expose = append(r.expose, ps...)
	}
	r.publishAll = f.publishAll
	for _, s := range f.addHosts {
		line, gateway, err := netstack.HostsLine(s)
		if err != nil {
			return r, err
		}
		r.hosts = append(r.hosts, line)
		r.hostGateway = r.hostGateway || gateway
	}
	r.dns, err = parseDNS(f.dns, f.dnsSearch, f.dnsOptions)
	return r, err
}

// parseLink reads a --link, NAME[:ALIAS], as Docker does, into NAME:ALIAS:
// ALIAS is NAME if not given. A slash before either, as Docker's older
// clients sent them (/db:/app/alias), is taken off, and with it any path.
func parseLink(v string) (string, error) {
	if v == "" {
		return "", errors.New("empty string specified for links")
	}
	parts := strings.SplitN(v, ":", 3)
	if len(parts) > 2 {
		return "", fmt.Errorf("bad format for links: %s", v)
	}
	name, alias := strings.TrimPrefix(parts[0], "/"), parts[0]
	if len(parts) == 2 {
		alias = parts[1]
	}
	alias = alias[strings.LastIndex(alias, "/")+1:]
	if name == "" || alias == "" {
		return "", fmt.Errorf("bad format for links: %s", v)
	}
	return name + ":" + alias, nil
}

// parseMACAddress checks a --mac-address, and gives it as Docker shows
// MACs: 02:00:00:aa:bb:cc.
func parseMACAddress(v string) (string, error) {
	hw, err := net.ParseMAC(v)
	if err != nil || len(hw) != 6 {
		return "", fmt.Errorf("%s is not a valid mac address", v)
	}
	if hw[0]&1 != 0 {
		return "", fmt.Errorf("%s is a multicast address, which cannot be a container's MAC address", v)
	}
	return hw.String(), nil
}

// errDefaultNetworkLinks refuses --link on runwhp's default network, where
// Docker's are legacy links on its bridge.
var errDefaultNetworkLinks = errors.New("--link needs a network made with runwhp network create: on runwhp's default network each container is alone behind a NAT of its own, so no link reaches another")

// parseDNS checks --dns, --dns-search and --dns-option, as Docker does:
// servers are IP addresses, IPv4 or IPv6, with no zone; a search domain is
// a domain name, or "." for none; options pass as given.
func parseDNS(servers, search, options []string) (dnsOptions, error) {
	var d dnsOptions
	for _, s := range servers {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return d, fmt.Errorf("--dns %s: not an IP address", s)
		}
		d.servers = append(d.servers, a.Unmap().String())
	}
	for _, s := range search {
		if s != "." {
			if s == "" || len(s) > 255 || strings.ContainsAny(s, " \t\n/") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, ".") {
				return d, fmt.Errorf("--dns-search %s: not a domain name", s)
			}
			s = strings.TrimSuffix(s, ".")
		}
		d.search = append(d.search, s)
	}
	for _, s := range options {
		if strings.TrimSpace(s) == "" || strings.ContainsAny(s, " \t\n") {
			return d, fmt.Errorf("--dns-option %q: an option is one word, such as ndots:2", s)
		}
		d.options = append(d.options, s)
	}
	return d, nil
}

// planNetwork checks what a container asks of the network together,
// resolving the networks it names in the store at root.
func planNetwork(root string, r networkRequest) (networkOptions, error) {
	n := networkOptions{hosts: r.hosts, hostGateway: r.hostGateway, dns: r.dns}
	ws := r.attach
	if len(ws) == 0 {
		ws = []networkWant{{name: network.User}}
	}
	for _, w := range ws {
		if strings.HasPrefix(w.name, container.NetworkContainerPrefix) {
			return planSharedNetwork(root, r, n)
		}
	}
	for _, w := range ws {
		if w.name == network.Host {
			return planHostNetwork(r, n)
		}
	}
	store := network.Open(root)
	seen := map[string]bool{}
	records := map[string]*network.Network{}
	for _, w := range ws {
		nw, err := store.Resolve(w.name)
		if err != nil {
			return n, err
		}
		if nw.IsBuiltin() {
			switch {
			case len(ws) > 1:
				return n, errors.New("conflicting options: cannot attach both user-defined and non-user-defined network-modes")
			case len(w.aliases) > 0:
				return n, errors.New("network-scoped aliases are only supported for user-defined networks")
			case len(w.links) > 0 && nw.Name == network.User:
				return n, errDefaultNetworkLinks
			case w.address():
				return n, fmt.Errorf("invalid config for network %s: invalid endpoint settings:\nuser-specified IP address is supported on user-defined networks only", w.name)
			}
			n.mode, n.enabled = nw.Name, nw.Name == network.User
			if n.enabled {
				n.mac = w.mac
			}
			break
		}
		if seen[nw.ID] {
			return n, fmt.Errorf("network %s is given more than once", nw.Name)
		}
		seen[nw.ID] = true
		records[nw.ID] = nw
		a := container.Attachment{Network: nw.ID, Name: nw.Name, Aliases: w.aliases, Links: w.links, MAC: w.mac}
		if w.ip != "" {
			ip, err := netip.ParseAddr(w.ip)
			if err != nil || !ip.Is4() {
				return n, fmt.Errorf("invalid IPv4 address: %s", w.ip)
			}
			if !nw.Subnet.Contains(ip) {
				return n, fmt.Errorf("invalid config for network %s: invalid endpoint settings:\nno configured subnet contains IP address %s", nw.Name, ip)
			}
			a.IPv4 = ip.String()
		}
		if w.ip6 != "" {
			ip, err := parseIPv6(w.ip6)
			if err != nil {
				return n, err
			}
			if !nw.IPv6 || !nw.Subnet6.Contains(ip) {
				return n, fmt.Errorf("invalid config for network %s: invalid endpoint settings:\nno configured subnet contains IP address %s", nw.Name, ip)
			}
			a.IPv6 = ip.String()
		}
		if n.mode == "" {
			n.mode = nw.Name
		}
		n.networks = append(n.networks, a)
		n.enabled = true
	}
	container.SortNetworks(n.networks)
	if !n.enabled && (len(r.publish) > 0 || n.hostGateway) {
		return n, fmt.Errorf("--network none cannot be combined with -p or --add-host NAME:host-gateway")
	}
	if !n.enabled && n.dns.given() {
		return n, errors.New("conflicting options: dns and the network mode")
	}
	if n.enabled {
		// The default addresses are read only when a port needs them, so
		// that a bad setting fails only what it would change.
		need := r.publishAll
		for _, p := range r.publish {
			need = need || !p.Host.Addr().IsValid()
		}
		if need {
			n.publishAddrs = hostBinding(n.networks, records)
			if n.publishAddrs == nil {
				var err error
				if n.publishAddrs, err = netstack.DefaultPublishAddresses(); err != nil {
					return n, err
				}
			}
		}
		n.publish = publishOn(r.publish, n.publishAddrs)
	}
	return n, nil
}

// parseIPv6 reads an --ip6 address: IPv6, with no zone, and not an IPv4
// address mapped into IPv6.
func parseIPv6(s string) (netip.Addr, error) {
	ip, err := netip.ParseAddr(s)
	if err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("invalid IPv6 address: %s", s)
	}
	return ip, nil
}

// planHostNetwork plans the network of a container made with --network
// host, on the host's network as Docker Desktop has it: the ports it
// listens on are published on the host's as it listens, and its loopback
// reaches the host's, through the default network's link, which takes it
// beyond the host too. Its hostname is the host's. Docker refuses what
// would give it an endpoint of its own, and discards -p's ports, saying
// so; -P and --expose it takes, and ignores.
func planHostNetwork(r networkRequest, n networkOptions) (networkOptions, error) {
	w := r.attach[0]
	switch {
	case len(r.attach) > 1:
		return n, errors.New("conflicting options: cannot attach both user-defined and non-user-defined network-modes")
	case len(w.aliases) > 0:
		return n, errors.New("network-scoped aliases are only supported for user-defined networks")
	case w.address():
		return n, fmt.Errorf("invalid config for network host: invalid endpoint settings:\n* user-specified IP address is supported on user-defined networks only\n* no configured subnet contains IP address %s", cmp.Or(w.ip, w.ip6))
	case len(w.links) > 0:
		return n, errors.New("conflicting options: host type networking can't be used with links. This would result in undefined behavior")
	}
	if len(r.publish) > 0 {
		n.warnings = append(n.warnings, "Published ports are discarded when using host network mode")
		for _, p := range r.publish {
			n.expose = append(n.expose, fmt.Sprintf("%d/%s", p.Guest, p.Protocol()))
		}
	}
	hostname, err := os.Hostname()
	if err != nil {
		return n, fmt.Errorf("the host's name: %w", err)
	}
	n.mode, n.enabled, n.hostname = network.Host, true, hostname
	return n, nil
}

// planSharedNetwork plans the network of a container made with --network
// container:NAME, which runs in that container's guest and shares its
// network, as Docker words what conflicts with that. A container that
// shares another's shares that one's host's: the guest's. One not found is
// looked for again as the container starts, as Docker does.
func planSharedNetwork(root string, r networkRequest, n networkOptions) (networkOptions, error) {
	w := r.attach[0]
	switch {
	case len(r.attach) > 1:
		return n, errors.New("conflicting options: cannot attach both user-defined and non-user-defined network-modes")
	case len(w.aliases) > 0:
		return n, errors.New("network-scoped aliases are only supported for user-defined networks")
	case w.address():
		return n, fmt.Errorf("invalid config for network %s: invalid endpoint settings:\nuser-specified IP address is supported on user-defined networks only", w.name)
	case len(w.links) > 0:
		return n, errors.New("conflicting options: container type network can't be used with links. This would result in undefined behavior")
	case len(r.publish) > 0 || r.publishAll:
		return n, errors.New("conflicting options: port publishing and the container type network mode")
	case len(r.expose) > 0:
		return n, errors.New("conflicting options: port exposing and the container type network mode")
	case len(r.dns.servers) > 0:
		return n, errors.New("conflicting options: dns and the network mode")
	case len(r.hosts) > 0 || r.hostGateway:
		return n, errors.New("conflicting options: custom host-to-IP mapping and the network mode")
	}
	ref := strings.TrimPrefix(w.name, container.NetworkContainerPrefix)
	if ref == "" {
		return n, errors.New("invalid network mode: invalid container format container:<name|id>")
	}
	n.hosts, n.hostGateway, n.enabled = nil, false, false
	store := container.Open(root)
	rec, err := store.Resolve(ref)
	if errors.Is(err, container.ErrNotFound) {
		n.mode = container.NetworkContainerPrefix + ref
		return n, nil
	}
	if err != nil {
		return n, err
	}
	for range 16 {
		id, ok := rec.Config.NetworkContainer()
		if !ok {
			break
		}
		next, err := store.Get(id)
		if err != nil {
			// Its host is gone: so is this one's.
			n.mode = container.NetworkContainerPrefix + id
			return n, nil
		}
		rec = next
	}
	n.mode, n.hostname = container.NetworkContainerPrefix+rec.ID, rec.Config.Hostname
	return n, nil
}

// hostBinding is where the network that publishes a container's ports, the
// first of its networks not internal, has ports published without an
// address listen, as its host_binding_ipv4 option says, or nil.
func hostBinding(as []container.Attachment, records map[string]*network.Network) []netip.Addr {
	for _, a := range as {
		nw := records[a.Network]
		if nw == nil || nw.Internal {
			continue
		}
		if b, ok := nw.HostBinding(); ok {
			return []netip.Addr{b}
		}
		return nil
	}
	return nil
}

// publishOn gives each port published without an address one on each of
// addrs, in their order, and keeps the others as they are.
func publishOn(ps []netstack.Port, addrs []netip.Addr) []netstack.Port {
	var out []netstack.Port
	for _, p := range ps {
		if p.Host.Addr().IsValid() {
			out = append(out, p)
			continue
		}
		for _, a := range addrs {
			q := p
			q.Host, q.Unaddressed = netip.AddrPortFrom(a, p.Host.Port()), true
			out = append(out, q)
		}
	}
	return out
}

// parsePublish reads -p [[IP:][HOSTPORT]:]CONTAINERPORT[/tcp|/udp].
// Without an IP the port's address is left out, for planNetwork to publish
// it on RUNWHP_PUBLISH_ADDRESS's addresses; without a host port, or with
// 0, it listens on any port the system has free, as Docker's random host
// ports.
func parsePublish(s string) (netstack.Port, error) {
	bad := func(format string, a ...any) (netstack.Port, error) {
		return netstack.Port{}, fmt.Errorf("-p %s: "+format, append([]any{s}, a...)...)
	}
	spec, protocol, _ := strings.Cut(s, "/")
	proto, err := netstack.ParseProto(protocol)
	if err != nil {
		return bad("%v", err)
	}
	i := strings.LastIndex(spec, ":")
	rest, guestPort := "", spec
	if i >= 0 {
		rest, guestPort = spec[:i], spec[i+1:]
	}
	hostIP, hostPort := "", rest
	if j := strings.LastIndex(rest, ":"); j >= 0 {
		hostIP, hostPort = rest[:j], rest[j+1:]
		hostIP = strings.TrimSuffix(strings.TrimPrefix(hostIP, "["), "]")
	}
	var ip netip.Addr
	if hostIP != "" {
		if ip, err = netip.ParseAddr(hostIP); err != nil {
			return bad("%q is not an IP address", hostIP)
		}
	}
	var hp uint16
	if hostPort != "" && hostPort != "0" {
		if hp, err = parsePort(hostPort); err != nil {
			return bad("host port: %v", err)
		}
	}
	gp, err := parsePort(guestPort)
	if err != nil {
		return bad("container port: %v", err)
	}
	return netstack.Port{Host: netip.AddrPortFrom(ip, hp), Guest: gp, Proto: proto}, nil
}

// parseExpose reads --expose PORT[-PORT][/PROTO], as Docker's: ports the
// container listens on, published only with -P.
func parseExpose(s string) ([]string, error) {
	spec, proto, _ := strings.Cut(s, "/")
	switch proto {
	case "":
		proto = "tcp"
	case "tcp", "udp", "sctp":
	default:
		return nil, fmt.Errorf("--expose %s: invalid protocol %q", s, proto)
	}
	lo, hi, isRange := strings.Cut(spec, "-")
	first, err := parsePort(lo)
	if err != nil {
		return nil, fmt.Errorf("--expose %s: %v", s, err)
	}
	last := first
	if isRange {
		if last, err = parsePort(hi); err != nil || last < first {
			return nil, fmt.Errorf("--expose %s: invalid range", s)
		}
	}
	var ps []string
	for p := int(first); p <= int(last); p++ {
		ps = append(ps, fmt.Sprintf("%d/%s", p, proto))
	}
	return ps, nil
}

// exposedPorts is what a container exposes, as Docker's ExposedPorts:
// its image's, those asked for, and those published, each once, sorted
// by number, then protocol.
func exposedPorts(image map[string]struct{}, asked []string, publish []netstack.Port) []string {
	seen := map[string]bool{}
	var ps []string
	add := func(p string) {
		if !strings.Contains(p, "/") {
			p += "/tcp"
		}
		if !seen[p] {
			seen[p] = true
			ps = append(ps, p)
		}
	}
	for p := range image {
		add(p)
	}
	for _, p := range asked {
		add(p)
	}
	for _, p := range publish {
		add(fmt.Sprintf("%d/%s", p.Guest, p.Protocol()))
	}
	slices.SortFunc(ps, comparePorts)
	return ps
}

// comparePorts orders "PORT/PROTO" by number, then protocol.
func comparePorts(a, b string) int {
	an, ap, _ := strings.Cut(a, "/")
	bn, bp, _ := strings.Cut(b, "/")
	x, _ := strconv.Atoi(an)
	y, _ := strconv.Atoi(bn)
	if c := cmp.Compare(x, y); c != 0 {
		return c
	}
	return cmp.Compare(ap, bp)
}

// publishAll is -P: every exposed TCP and UDP port not already published,
// on a random host port of each of addrs, and the SCTP ones it cannot
// publish.
func publishAll(exposed []string, publish []netstack.Port, addrs []netip.Addr) (more []netstack.Port, skipped []string) {
	have := map[string]bool{}
	for _, p := range publish {
		have[fmt.Sprintf("%d/%s", p.Guest, p.Protocol())] = true
	}
	for _, e := range exposed {
		n, protocol, _ := strings.Cut(e, "/")
		proto, err := netstack.ParseProto(protocol)
		if err != nil {
			skipped = append(skipped, e)
			continue
		}
		port, err := parsePort(n)
		if err != nil || have[e] {
			continue
		}
		have[e] = true
		for _, a := range addrs {
			more = append(more, netstack.Port{Host: netip.AddrPortFrom(a, 0), Guest: port, Proto: proto, Unaddressed: true})
		}
	}
	return more, skipped
}

func parsePort(s string) (uint16, error) {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("%q is not a port number (ranges are not supported)", s)
	}
	return uint16(n), nil
}
