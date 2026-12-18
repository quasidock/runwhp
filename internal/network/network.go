// Package network keeps runwhp's user-defined networks in the store, and
// what the runwhps running containers on them need to find each other.
//
// Layout, under the store's root:
//
//	networks\lock                         locked while a network is made or
//	                                      removed, or addresses handed out
//	networks\names\<name>                 the ID of the network called name
//	networks\<id>\network.json            the network: Network
//	networks\<id>\endpoints\<cid>.json    a container booted on it: Endpoint
//
// A network has a subnet of its own, given as it is made or chosen from the
// pools Docker's are, past those the host or other networks use, and a
// gateway, given or the first address of its range or subnet, as Docker's
// default IPAM gives them. An endpoint is a container's lease on an
// address, made as its VM boots and removed as it stops, as Docker hands
// out addresses as containers start. The runwhp running the container holds
// the endpoint's file open, sharing it for reading but not deleting, for as
// long as the VM runs: whether anyone can open it for deleting says whether
// it is live, as a container's lock file says whether it runs, and an
// endpoint whose runwhp died is reclaimed by the next lease.
package network

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/netswitch"
)

// Network is a network, as network.json records it.
type Network struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Created time.Time    `json:"created"`
	Driver  string       `json:"driver"`
	Subnet  netip.Prefix `json:"subnet"`
	Gateway netip.Addr   `json:"gateway"`
	// IPRange is where addresses are handed out from, if not the whole
	// subnet; Aux addresses never handed out, by name, of either family.
	IPRange netip.Prefix          `json:"ipRange,omitzero"`
	Aux     map[string]netip.Addr `json:"aux,omitempty"`
	// IPv6 networks have an IPv6 subnet too, Subnet6, with its gateway and
	// range, as network create --ipv6 gives Docker's; NoIPv4 ones, which
	// --ipv4=false makes, have no IPv4 subnet, and Subnet, Gateway and
	// IPRange are not set. IPv6First lists the IPv6 configuration first,
	// as Docker lists the configurations given before those it chose.
	IPv6      bool         `json:"ipv6,omitempty"`
	NoIPv4    bool         `json:"noIPv4,omitempty"`
	Subnet6   netip.Prefix `json:"subnet6,omitzero"`
	Gateway6  netip.Addr   `json:"gateway6,omitzero"`
	IPRange6  netip.Prefix `json:"ipRange6,omitzero"`
	IPv6First bool         `json:"ipv6First,omitempty"`
	// Internal networks reach nothing beyond their containers.
	Internal bool `json:"internal,omitempty"`
	// Options are the driver's options, as -o gave them, and IPAMOptions
	// --ipam-opt's, which Docker's default IPAM keeps and ignores.
	Options     map[string]string `json:"options,omitempty"`
	IPAMOptions map[string]string `json:"ipamOptions,omitempty"`
	// Labels are network create --label's, as Docker keeps them.
	Labels map[string]string `json:"labels,omitempty"`
}

// The built-in networks, which no store records: the default network every
// container is alone on, none, and the host's, whose containers listen and
// reach localhost on the host's loopback, as Docker Desktop's do.
const (
	User = "user"
	None = "none"
	Host = "host"
)

// Builtin is the built-in network called name, or nil. bridge and default
// are other names for user, as Docker calls its default network.
func Builtin(name string) *Network {
	switch name {
	case User, "bridge", "default":
		return &Network{ID: builtinID(User), Name: User, Driver: "user", Subnet: netstack.Subnet, Gateway: netstack.Gateway}
	case None:
		return &Network{ID: builtinID(None), Name: None, Driver: "null"}
	case Host:
		return &Network{ID: builtinID(Host), Name: Host, Driver: "host"}
	}
	return nil
}

// builtins are the built-in networks' names.
var builtins = []string{User, None, Host}

// IsBuiltin reports whether n is one of the built-in networks.
func (n *Network) IsBuiltin() bool {
	return n.Driver == "user" || n.Driver == "null" || n.Driver == "host"
}

func builtinID(name string) string {
	sum := sha256.Sum256([]byte("runwhp-network-" + name))
	return hex.EncodeToString(sum[:])
}

// Short is the ID's first 12 digits.
func (n *Network) Short() string { return n.ID[:12] }

// HasIPv4 reports whether the network has IPv4 addresses, as all but those
// --ipv4=false makes have.
func (n *Network) HasIPv4() bool { return !n.NoIPv4 }

// Addresses are the addresses of a guest at ip and ip6 on the network, as
// its stack serves them: the gateway answers DNS too, at either address.
func (n *Network) Addresses(ip, ip6 netip.Addr) netstack.Addresses {
	a := netstack.Addresses{GatewayMAC: n.GatewayMAC()}
	if n.HasIPv4() {
		a.Subnet, a.Gateway, a.DNS, a.Guest = n.Subnet, n.Gateway, n.Gateway, ip
	}
	if n.IPv6 {
		a.Subnet6, a.Gateway6, a.Guest6 = n.Subnet6, n.Gateway6, ip6
	}
	return a
}

// GatewayMAC is the MAC the network's gateway answers at.
func (n *Network) GatewayMAC() [6]byte {
	if n.HasIPv4() {
		return netswitch.MAC(n.Gateway)
	}
	return netswitch.MAC(n.Gateway6)
}

// Errors, in Docker's words.
var (
	ErrNotFound   = errors.New("not found")
	ErrExists     = errors.New("already exists")
	ErrPredefined = errors.New("operation is not permitted on a predefined network")
	ErrActive     = errors.New("has active endpoints")
	ErrInUse      = errors.New("address already in use")
	ErrNoSubnet   = errors.New("no subnet left")
	// ErrInvalid marks options that create refuses as they are; the
	// error's text is Docker's own.
	ErrInvalid = errors.New("invalid network options")
)

// invalid is an error of ErrInvalid's kind, with its own text.
type invalid struct{ error }

func (e invalid) Is(target error) bool { return target == ErrInvalid }
func (e invalid) Unwrap() error        { return e.error }

// NotFound is the error for a network ref does not name.
func NotFound(ref string) error { return fmt.Errorf("network %s %w", ref, ErrNotFound) }

// predefined names a built-in network can be asked for by, and that no
// network of the user's may have.
var predefined = []string{"bridge", "default", "host", None, User}

// predefinedError is Docker's refusal for name, or nil.
func predefinedError(name string) error {
	for _, p := range predefined {
		if strings.EqualFold(name, p) {
			return fmt.Errorf("operation is not permitted on predefined %s network: %w", strings.ToLower(name), ErrPredefined)
		}
	}
	return nil
}

// pools are the subnets networks are given, in order, as Docker's default
// address pools give them: 172.17.0.0/16 to 172.31.0.0/16, then
// 192.168.0.0/16 in /20s. 172.17.0.0/16 is Docker's own bridge's, so the
// first network gets 172.18.0.0/16, as with Docker.
func pools() []netip.Prefix {
	var ps []netip.Prefix
	for b := 18; b <= 31; b++ {
		ps = append(ps, netip.PrefixFrom(netip.AddrFrom4([4]byte{172, byte(b), 0, 0}), 16))
	}
	for c := 0; c < 256; c += 16 {
		ps = append(ps, netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, byte(c), 0}), 20))
	}
	return ps
}

// pickSubnet is the first pool that overlaps none of taken.
func pickSubnet(taken []netip.Prefix) (netip.Prefix, error) {
next:
	for _, p := range pools() {
		for _, t := range taken {
			if p.Overlaps(t) {
				continue next
			}
		}
		return p, nil
	}
	return netip.Prefix{}, fmt.Errorf("every subnet runwhp gives networks overlaps another network or one of the host's: %w", ErrNoSubnet)
}

// pickAddress is ip if it is free, or the lowest free IPv4 address in the
// network's range, or subnet, as Docker hands them out: never its own or
// broadcast address, its gateway or an auxiliary address. used are the
// addresses live endpoints have.
func pickAddress(n *Network, ip netip.Addr, used map[netip.Addr]bool) (netip.Addr, error) {
	return n.pick(false, ip, used)
}

// pickAddress6 is pickAddress for IPv6, which keeps no broadcast address
// but its subnet-router anycast one, the subnet's first. On a network
// with no IPv4, whose MACs come from their addresses' last 32 bits, an
// address whose last 32 bits a live endpoint's share is in use too.
func pickAddress6(n *Network, ip netip.Addr, used map[netip.Addr]bool) (netip.Addr, error) {
	return n.pick(true, ip, used)
}

func (n *Network) pick(v6 bool, ip netip.Addr, used map[netip.Addr]bool) (netip.Addr, error) {
	sub, pool, family := n.Subnet, n.pool(), "IPv4"
	if v6 {
		sub, pool, family = n.Subnet6, n.pool6(), "IPv6"
	}
	var macs map[[6]byte]netip.Addr
	if v6 && !n.HasIPv4() {
		// The gateway's MAC too, which the local stack answers at.
		macs = map[[6]byte]netip.Addr{}
		if n.Gateway6.IsValid() {
			macs[netswitch.MAC(n.Gateway6)] = n.Gateway6
		}
		for a := range used {
			if a.Is6() {
				macs[netswitch.MAC(a)] = a
			}
		}
	}
	free := func(a netip.Addr) bool {
		if used[a] || n.reserved(a) {
			return false
		}
		_, clash := macs[netswitch.MAC(a)]
		return !clash
	}
	if ip.IsValid() {
		if !sub.IsValid() || !sub.Contains(ip) {
			return netip.Addr{}, fmt.Errorf("invalid endpoint settings:\nno configured subnet contains IP address %s", ip)
		}
		if other, clash := macs[netswitch.MAC(ip)]; clash && other != ip {
			return netip.Addr{}, fmt.Errorf("address %s on network %s: its last 32 bits are %s's, from which runwhp makes MAC addresses on a network without IPv4: %w", ip, n.Name, other, ErrInUse)
		}
		if !free(ip) {
			return netip.Addr{}, fmt.Errorf("address %s on network %s: %w", ip, n.Name, ErrInUse)
		}
		return ip, nil
	}
	p := pool.Masked()
	for a := p.Addr(); a.IsValid() && p.Contains(a); a = a.Next() {
		if free(a) {
			return a, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("no available %s addresses on this network's address pools: %s (%s)", family, n.Name, n.ID)
}

// ulaSubnet is the subnet ID'th /64 of the unique local /48 whose global ID
// is global, as Docker's default IPAM hands IPv6 subnets out of a /48 of
// its own.
func ulaSubnet(global [5]byte, id uint16) netip.Prefix {
	var b [16]byte
	b[0] = 0xfd
	copy(b[1:6], global[:])
	b[6], b[7] = byte(id>>8), byte(id)
	return netip.PrefixFrom(netip.AddrFrom16(b), 64)
}

// pickSubnet6 is the lowest /64 of the /48 global names that overlaps none
// of taken.
func pickSubnet6(global [5]byte, taken []netip.Prefix) (netip.Prefix, error) {
next:
	for id := 0; id <= 0xffff; id++ {
		p := ulaSubnet(global, uint16(id))
		for _, t := range taken {
			if p.Overlaps(t) {
				continue next
			}
		}
		return p, nil
	}
	return netip.Prefix{}, fmt.Errorf("every IPv6 subnet of runwhp's unique local prefix overlaps another network or one of the host's: %w", ErrNoSubnet)
}

// lastAddr is the subnet's broadcast address.
func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= 1<<(32-p.Bits()) - 1
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// Size is how many addresses the subnet has, and InUse how many a network
// with n live endpoints uses, counting its own address, its gateway and
// its broadcast address, as Docker counts them.
func (n *Network) Size() uint64 {
	if !n.Subnet.IsValid() {
		return 0
	}
	return 1 << (32 - n.Subnet.Bits())
}

// SortByName sorts networks by name, as Docker's CLI lists them.
func SortByName(ns []*Network) {
	sort.Slice(ns, func(i, j int) bool { return ns[i].Name < ns[j].Name })
}

// Endpoint is a container's lease on an address on a network, as its
// endpoint file records it: IP on a network with IPv4, IPv6 on one with
// IPv6.
type Endpoint struct {
	Network   string     `json:"network"`
	Container string     `json:"container"`
	ID        string     `json:"endpointID"`
	IP        netip.Addr `json:"ip"`
	IPv6      netip.Addr `json:"ipv6,omitzero"`
	Hostname  string     `json:"hostname,omitempty"`
	Aliases   []string   `json:"aliases,omitempty"`
	// Pipe is where the runwhp running the container takes links.
	Pipe string `json:"pipe"`
	// MACAddr is the MAC the container asked for, with --mac-address; the
	// zero MAC means runwhp's, from its address.
	MACAddr [6]byte `json:"mac,omitzero"`
}

// MAC is the endpoint's MAC address: the one it asked for, or one from its
// IPv4 address, or on a network without IPv4 its IPv6 one.
func (e Endpoint) MAC() [6]byte {
	if e.MACAddr != ([6]byte{}) {
		return e.MACAddr
	}
	return netswitch.MAC(e.Addr())
}

// Addr is the endpoint's IPv4 address, or on a network without IPv4 its
// IPv6 one: the address its MAC comes from.
func (e Endpoint) Addr() netip.Addr {
	if e.IP.IsValid() {
		return e.IP
	}
	return e.IPv6
}

// Valid reports whether the endpoint has an address, as one written whole
// has.
func (e Endpoint) Valid() bool { return e.IP.IsValid() || e.IPv6.IsValid() }

// Peer is the endpoint as a router sees it.
func (e Endpoint) Peer() netswitch.Peer {
	return netswitch.Peer{Container: e.Container, IP: e.IP, IPv6: e.IPv6, MAC: e.MAC()}
}
