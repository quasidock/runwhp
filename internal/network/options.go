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
}

// check checks the options on their own, in Docker's words: those its CLI
// says first, then its daemon's.
func (o *CreateOptions) check() error {
	if err := checkOptions(o.Options); err != nil {
		return err
	}
	sub := o.Subnet
	if !sub.IsValid() {
		switch {
		case o.Gateway.IsValid(), o.IPRange.IsValid():
			return fmt.Errorf("every ip-range or gateway must have a corresponding subnet")
		}
		for _, a := range o.sortedAux() {
			return fmt.Errorf("no matching subnet for aux-address %s", o.Aux[a])
		}
		return nil
	}
	if !sub.Addr().Is4() {
		return fmt.Errorf("invalid subnet %s: runwhp's networks are IPv4 only", sub)
	}
	if o.Gateway.IsValid() && !sub.Contains(o.Gateway) {
		return fmt.Errorf("no matching subnet for gateway %s", o.Gateway)
	}
	if o.IPRange.IsValid() && !sub.Contains(o.IPRange.Addr()) {
		return fmt.Errorf("no matching subnet for range %s", o.IPRange)
	}
	for _, name := range o.sortedAux() {
		if !sub.Contains(o.Aux[name]) {
			return fmt.Errorf("no matching subnet for aux-address %s", o.Aux[name])
		}
	}
	if sub != sub.Masked() {
		return fmt.Errorf("invalid network config:\ninvalid subnet %s: it should be %s", sub, sub.Masked())
	}
	if r := o.IPRange; r.IsValid() {
		if r.Bits() < sub.Bits() {
			return fmt.Errorf("invalid network config:\ninvalid ip-range %s: CIDR block is bigger than its parent subnet %s", r, sub)
		}
		if r != r.Masked() {
			return fmt.Errorf("invalid network config:\ninvalid ip-range %s: it should be %s", r, r.Masked())
		}
	}
	n := &Network{Subnet: sub, IPRange: o.IPRange}
	if g := o.Gateway; g.IsValid() && n.special(g) {
		return fmt.Errorf("failed to allocate gateway (%s): Address already in use", g)
	}
	gw := o.Gateway
	if !gw.IsValid() {
		gw = n.firstFree()
	}
	seen := map[netip.Addr]bool{gw: true}
	for _, name := range o.sortedAux() {
		a := o.Aux[name]
		if seen[a] || n.special(a) {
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

// special reports whether a is the subnet's own address or its broadcast
// one, which no container nor gateway may have, as Docker keeps them, but
// for a /31 or /32, which have neither.
func (n *Network) special(a netip.Addr) bool {
	if n.Subnet.Bits() >= 31 {
		return false
	}
	return a == n.Subnet.Masked().Addr() || a == lastAddr(n.Subnet)
}

// pool is where addresses are handed out from: the range, or the subnet.
func (n *Network) pool() netip.Prefix {
	if n.IPRange.IsValid() {
		return n.IPRange
	}
	return n.Subnet
}

// firstFree is the pool's first address that is not special: the gateway
// Docker gives a network not given one.
func (n *Network) firstFree() netip.Addr {
	p := n.pool().Masked()
	for a := p.Addr(); a.IsValid() && p.Contains(a); a = a.Next() {
		if !n.special(a) {
			return a
		}
	}
	return p.Addr()
}

// reserved reports whether a is the network's to keep: special, the
// gateway, or an auxiliary address.
func (n *Network) reserved(a netip.Addr) bool {
	if a == n.Gateway || n.special(a) {
		return true
	}
	for _, x := range n.Aux {
		if a == x {
			return true
		}
	}
	return false
}

// Reserved is how many of the subnet's addresses the network keeps: its
// own and its broadcast address, its gateway and its auxiliary ones.
func (n *Network) Reserved() uint64 {
	if !n.Subnet.IsValid() {
		return 0
	}
	return uint64(len(n.reservedSet()))
}

// Dynamic is how many addresses the pool has for containers not given one.
func (n *Network) Dynamic() uint64 {
	if !n.Subnet.IsValid() {
		return 0
	}
	p := n.pool().Masked()
	size := uint64(1) << (32 - p.Bits())
	for a := range n.reservedSet() {
		if p.Contains(a) {
			size--
		}
	}
	return size
}

// InPool reports whether a is in the pool.
func (n *Network) InPool(a netip.Addr) bool { return n.pool().Contains(a) }

func (n *Network) reservedSet() map[netip.Addr]bool {
	s := map[netip.Addr]bool{n.Gateway: true}
	for _, a := range n.Aux {
		s[a] = true
	}
	if n.Subnet.Bits() < 31 {
		s[n.Subnet.Masked().Addr()], s[lastAddr(n.Subnet)] = true, true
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
				return fmt.Errorf("%s=true is not supported: runwhp's networks are IPv4 only", k)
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
