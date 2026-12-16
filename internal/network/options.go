package network

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/quasidock/runwhp/internal/netstack"
)

// CreateOptions are what network create may be given beyond a name, as
// Docker's bridge driver and default IPAM take them.
type CreateOptions struct {
	Labels map[string]string
	// Subnet is the network's subnet, chosen if not given; Gateway its
	// gateway, the first address of IPRange, or the subnet, if not given.
	Subnet  netip.Prefix
	Gateway netip.Addr
	// IPRange is where containers' addresses are handed out from, in the
	// subnet; all of it if not given.
	IPRange netip.Prefix
	// Aux are addresses never handed out, by name, as --aux-address
	// names them.
	Aux map[string]netip.Addr
	// Internal networks reach nothing beyond their containers.
	Internal bool
	// Options are the driver's, -o's; IPAMOptions --ipam-opt's, kept.
	Options     map[string]string
	IPAMOptions map[string]string
	// IPv6 makes the network IPv6 too, on Subnet6, chosen if not given,
	// with Gateway6 and IPRange6 as Subnet's; NoIPv4 makes it IPv6 alone.
	// Without IPv6, the IPv6 fields are dropped, and with NoIPv4 the IPv4
	// ones, as Docker drops their configurations. IPv6First lists the
	// IPv6 configuration first, as it was given first.
	IPv6, NoIPv4 bool
	Subnet6      netip.Prefix
	Gateway6     netip.Addr
	IPRange6     netip.Prefix
	IPv6First    bool
}

// MinMTU6 is the least MTU IPv6 takes, under which Linux turns it off on a
// link.
const MinMTU6 = 1280

// normalize drops the configuration of a family the network will not have,
// as Docker drops it.
func (o *CreateOptions) normalize() {
	if !o.IPv6 {
		o.Subnet6, o.Gateway6, o.IPRange6, o.IPv6First = netip.Prefix{}, netip.Addr{}, netip.Prefix{}, false
		for k, a := range o.Aux {
			if a.Is6() {
				if len(o.Aux) == 1 {
					o.Aux = nil
					break
				}
				delete(o.Aux, k)
			}
		}
	}
	if o.NoIPv4 {
		o.Subnet, o.Gateway, o.IPRange = netip.Prefix{}, netip.Addr{}, netip.Prefix{}
	}
}

// check checks the options on their own, in Docker's words: those its CLI
// says first, then its daemon's.
func (o *CreateOptions) check() error {
	if err := checkOptions(o.Options); err != nil {
		return err
	}
	if o.NoIPv4 && !o.IPv6 {
		return fmt.Errorf("IPv4 or IPv6 must be enabled")
	}
	if o.IPv6 {
		if mtu, err := strconv.Atoi(o.Options[OptMTU]); err == nil && mtu < MinMTU6 {
			return fmt.Errorf("Cannot read IPv6 setup for bridge: an MTU of %d is below the %d IPv6 needs", mtu, MinMTU6)
		}
	}
	if (o.Subnet.IsValid() && !o.Subnet.Addr().Is4()) || (o.Subnet6.IsValid() && !o.Subnet6.Addr().Is6()) {
		return fmt.Errorf("invalid subnet: an IPv4 subnet in Subnet, and an IPv6 one in Subnet6")
	}
	var aux4, aux6 []string
	for _, name := range o.sortedAux() {
		if o.Aux[name].Is4() {
			aux4 = append(aux4, name)
		} else {
			aux6 = append(aux6, name)
		}
	}
	if err := checkFamily(o.Subnet, o.Gateway, o.IPRange, o.Aux, aux4, false); err != nil {
		return err
	}
	return checkFamily(o.Subnet6, o.Gateway6, o.IPRange6, o.Aux, aux6, true)
}

// checkFamily checks one family's subnet, gateway, range and auxiliary
// addresses, those auxNames names.
func checkFamily(sub netip.Prefix, gateway netip.Addr, rng netip.Prefix, aux map[string]netip.Addr, auxNames []string, v6 bool) error {
	if !sub.IsValid() {
		switch {
		case gateway.IsValid(), rng.IsValid():
			return fmt.Errorf("every ip-range or gateway must have a corresponding subnet")
		}
		for _, a := range auxNames {
			return fmt.Errorf("no matching subnet for aux-address %s", aux[a])
		}
		return nil
	}
	if gateway.IsValid() && !sub.Contains(gateway) {
		return fmt.Errorf("no matching subnet for gateway %s", gateway)
	}
	if rng.IsValid() && !sub.Contains(rng.Addr()) {
		return fmt.Errorf("no matching subnet for range %s", rng)
	}
	for _, name := range auxNames {
		if !sub.Contains(aux[name]) {
			return fmt.Errorf("no matching subnet for aux-address %s", aux[name])
		}
	}
	if sub != sub.Masked() {
		return fmt.Errorf("invalid network config:\ninvalid subnet %s: it should be %s", sub, sub.Masked())
	}
	if rng.IsValid() {
		if rng.Bits() < sub.Bits() {
			return fmt.Errorf("invalid network config:\ninvalid ip-range %s: CIDR block is bigger than its parent subnet %s", rng, sub)
		}
		if rng != rng.Masked() {
			return fmt.Errorf("invalid network config:\ninvalid ip-range %s: it should be %s", rng, rng.Masked())
		}
	}
	if g := gateway; g.IsValid() && special(sub, g) {
		return fmt.Errorf("failed to allocate gateway (%s): Address already in use", g)
	}
	gw := gateway
	if !gw.IsValid() {
		gw = firstFree(sub, rng)
	}
	seen := map[netip.Addr]bool{gw: true}
	for _, name := range auxNames {
		a := aux[name]
		if seen[a] || special(sub, a) {
			return fmt.Errorf("failed to allocate secondary ip address (%s:%s): Address already in use", name, a)
		}
		seen[a] = true
	}
	return nil
}

func (o *CreateOptions) sortedAux() []string {
	names := make([]string, 0, len(o.Aux))
	for k := range o.Aux {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// special reports whether a is a subnet's own address or its broadcast
// one, which no container nor gateway may have, as Docker keeps them, but
// for a /31 or /32, which have neither; of an IPv6 subnet, which has no
// broadcast address, its subnet-router anycast address, the first, but
// for a /127 or /128.
func special(sub netip.Prefix, a netip.Addr) bool {
	if !sub.IsValid() {
		return false
	}
	if sub.Addr().Is6() {
		return sub.Bits() < 127 && a == sub.Masked().Addr()
	}
	if sub.Bits() >= 31 {
		return false
	}
	return a == sub.Masked().Addr() || a == lastAddr(sub)
}

func (n *Network) special(a netip.Addr) bool {
	if a.Is6() {
		return special(n.Subnet6, a)
	}
	return special(n.Subnet, a)
}

// pool is where IPv4 addresses are handed out from: the range, or the
// subnet; pool6 where IPv6 ones are.
func (n *Network) pool() netip.Prefix {
	if n.IPRange.IsValid() {
		return n.IPRange
	}
	return n.Subnet
}

func (n *Network) pool6() netip.Prefix {
	if n.IPRange6.IsValid() {
		return n.IPRange6
	}
	return n.Subnet6
}

// firstFree is the first address of the range, or of the subnet, that is
// not special: the gateway Docker gives a network not given one.
func firstFree(sub, rng netip.Prefix) netip.Addr {
	p := sub
	if rng.IsValid() {
		p = rng
	}
	p = p.Masked()
	for a := p.Addr(); a.IsValid() && p.Contains(a); a = a.Next() {
		if !special(sub, a) {
			return a
		}
	}
	return p.Addr()
}

func (n *Network) firstFree() netip.Addr { return firstFree(n.Subnet, n.IPRange) }

// reserved reports whether a is the network's to keep: special, a
// gateway, or an auxiliary address.
func (n *Network) reserved(a netip.Addr) bool {
	if (a.Is4() && a == n.Gateway) || (a.Is6() && a == n.Gateway6) || n.special(a) {
		return true
	}
	for _, x := range n.Aux {
		if a == x {
			return true
		}
	}
	return false
}

// Reserved is how many of the IPv4 subnet's addresses the network keeps:
// its own and its broadcast address, its gateway and its auxiliary ones;
// Reserved6 how many of the IPv6 subnet's.
func (n *Network) Reserved() uint64 {
	if !n.Subnet.IsValid() {
		return 0
	}
	return uint64(len(n.reservedSet(false)))
}

func (n *Network) Reserved6() uint64 {
	if !n.Subnet6.IsValid() {
		return 0
	}
	return uint64(len(n.reservedSet(true)))
}

// Dynamic is how many addresses the IPv4 pool has for containers not given
// one; Dynamic6 the IPv6 pool, as many as a uint64 counts.
func (n *Network) Dynamic() uint64 {
	if !n.Subnet.IsValid() {
		return 0
	}
	return dynamic(n.pool().Masked(), n.reservedSet(false))
}

func (n *Network) Dynamic6() uint64 {
	if !n.Subnet6.IsValid() {
		return 0
	}
	return dynamic(n.pool6().Masked(), n.reservedSet(true))
}

func dynamic(p netip.Prefix, reserved map[netip.Addr]bool) uint64 {
	hostBits := p.Addr().BitLen() - p.Bits()
	in := uint64(0)
	for a := range reserved {
		if p.Contains(a) {
			in++
		}
	}
	switch {
	case hostBits > 64:
		return ^uint64(0)
	case hostBits == 64:
		return ^uint64(0) - in + 1
	}
	return uint64(1)<<hostBits - in
}

// InPool reports whether a is in the pool of its family.
func (n *Network) InPool(a netip.Addr) bool {
	if a.Is6() {
		return n.pool6().Contains(a)
	}
	return n.pool().Contains(a)
}

func (n *Network) reservedSet(v6 bool) map[netip.Addr]bool {
	sub, gw := n.Subnet, n.Gateway
	if v6 {
		sub, gw = n.Subnet6, n.Gateway6
	}
	s := map[netip.Addr]bool{gw: true}
	for _, a := range n.Aux {
		if a.Is6() == v6 {
			s[a] = true
		}
	}
	switch {
	case v6 && sub.Bits() < 127:
		s[sub.Masked().Addr()] = true
	case !v6 && sub.Bits() < 31:
		s[sub.Masked().Addr()], s[lastAddr(sub)] = true, true
	}
	return s
}

// The bridge driver's options runwhp honours, as Docker names them.
const (
	OptMTU         = "com.docker.network.driver.mtu"
	OptHostBinding = "com.docker.network.bridge.host_binding_ipv4"
	OptICC         = "com.docker.network.bridge.enable_icc"
	OptIfacePrefix = "com.docker.network.container_iface_prefix"
	optMasquerade  = "com.docker.network.bridge.enable_ip_masquerade"
	optGatewayMode = "com.docker.network.bridge.gateway_mode_ipv4"
	optInhibitIPv4 = "com.docker.network.bridge.inhibit_ipv4"
)

// checkOptions checks the driver's options as Docker's bridge driver does,
// in its words, and refuses those that would have runwhp route containers'
// addresses beyond their networks, which it cannot: they reach beyond only
// through the host's sockets. Others, the bridge's name and keys Docker
// does not know among them, are kept, and change nothing, as with Docker.
func checkOptions(opts map[string]string) error {
	parseBool := func(k string) (bool, error) {
		b, err := strconv.ParseBool(opts[k])
		if err != nil {
			return false, fmt.Errorf("failed to parse %s value: %s (%v)", k, opts[k], err)
		}
		return b, nil
	}
	for _, k := range sortedKeys(opts) {
		v := opts[k]
		switch k {
		case OptMTU:
			mtu, err := strconv.Atoi(v)
			switch {
			case err != nil:
				return fmt.Errorf("failed to parse %s value: %s (%v)", k, v, err)
			case mtu < 68 || mtu > 65535:
				return fmt.Errorf("invalid argument")
			case mtu > netstack.MTU:
				return fmt.Errorf("%s=%d: runwhp's links carry at most %d bytes", k, mtu, netstack.MTU)
			}
		case OptHostBinding:
			if _, err := netip.ParseAddr(v); err != nil {
				return fmt.Errorf("failed to parse %s value: %s (nil ip)", k, v)
			}
		case OptICC:
			if _, err := parseBool(k); err != nil {
				return err
			}
		case OptIfacePrefix:
			if v == "" || len(v) > 12 || strings.Trim(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
				return fmt.Errorf("%s=%q: give up to 12 letters, digits, - or _, for interface names", k, v)
			}
		case optMasquerade:
			b, err := parseBool(k)
			if err != nil {
				return err
			}
			if !b {
				return fmt.Errorf("%s=false is not supported: runwhp's containers reach beyond their networks only through the host's sockets", k)
			}
		case optInhibitIPv4:
			b, err := parseBool(k)
			if err != nil {
				return err
			}
			if b {
				return fmt.Errorf("%s=true is not supported: runwhp's containers reach beyond their networks only through their gateway", k)
			}
		case optGatewayMode:
			if v != "nat" && v != "nat-unprotected" {
				return fmt.Errorf("%s=%s is not supported: runwhp's containers reach beyond their networks only through the host's sockets, as with nat", k, v)
			}
		}
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// MTU is the network's links' MTU: -o com.docker.network.driver.mtu's, or
// runwhp's own.
func (n *Network) MTU() int {
	if mtu, err := strconv.Atoi(n.Options[OptMTU]); err == nil && mtu > 0 && mtu <= netstack.MTU {
		return mtu
	}
	return netstack.MTU
}

// HostBinding is where the ports of a container this network publishes
// for listen when published without an address, if the network says.
func (n *Network) HostBinding() (netip.Addr, bool) {
	a, err := netip.ParseAddr(n.Options[OptHostBinding])
	return a.Unmap(), err == nil
}

// Isolated reports whether the network's containers may not reach each
// other, as enable_icc=false has Docker drop their traffic; they still
// find each other's names.
func (n *Network) Isolated() bool {
	b, err := strconv.ParseBool(n.Options[OptICC])
	return err == nil && !b
}

// IfacePrefix is what a container's interface on the network is named
// after: eth, or the network's container_iface_prefix.
func (n *Network) IfacePrefix() string {
	if p := n.Options[OptIfacePrefix]; p != "" {
		return p
	}
	return "eth"
}
