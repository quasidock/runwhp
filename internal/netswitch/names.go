package netswitch

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/quasidock/runwhp/internal/netstack"
)

// NameDirectory knows the names of the guests on one network.
type NameDirectory interface {
	// Resolve is the addresses of the guests that name names: the
	// container's name, one of its aliases on the network, the first 12
	// digits of its ID or its hostname, in any case, alone or followed by
	// a dot and the network's name. This guest's own count. It may look
	// again, briefly, for a name it does not know.
	Resolve(name string) []netip.Addr
	// NameOf is the name of the guest at ip, as NAME.NETWORK.
	NameOf(ip netip.Addr) (string, bool)
}

// Linked is a network's names, with links: aliases that, for the guest
// alone, name what another name names on the network, as Docker's --link
// does on a user-defined network. Links maps each alias, in lower case, to
// that name. An alias whose name resolves to nothing is looked up as any
// other name.
type Linked struct {
	NameDirectory
	Links map[string]string
}

// Resolve implements NameDirectory.
func (l Linked) Resolve(name string) []netip.Addr {
	if target, ok := l.Links[strings.ToLower(name)]; ok {
		if addrs := l.NameDirectory.Resolve(target); len(addrs) > 0 {
			return addrs
		}
	}
	return l.NameDirectory.Resolve(name)
}

// LinkMap reads links, NAME:ALIAS, into Linked's Links; nil for none.
func LinkMap(links []string) map[string]string {
	if len(links) == 0 {
		return nil
	}
	m := make(map[string]string, len(links))
	for _, l := range links {
		name, alias, ok := strings.Cut(l, ":")
		if !ok {
			alias = name
		}
		m[strings.ToLower(alias)] = name
	}
	return m
}

// Names answers DNS for a guest as Docker's embedded server does on
// user-defined networks: names of guests on the guest's networks, the first
// of its networks that knows a name answering, and everything else through
// Next, the host's resolver. Without Next, as for a guest whose networks
// are all internal, everything else fails, which DNS answers SERVFAIL, as
// Docker's does. Set changes both while names are answered, as the guest
// joins and leaves networks; the fields are set only before.
type Names struct {
	Networks []NameDirectory
	Next     netstack.Resolver

	mu sync.RWMutex
}

// Set has the guest's names be those of networks, and others go to next,
// from now on.
func (n *Names) Set(networks []NameDirectory, next netstack.Resolver) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.Networks, n.Next = slices.Clone(networks), next
}

// now is the networks and the next resolver as they are.
func (n *Names) now() ([]NameDirectory, netstack.Resolver) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.Next == nil {
		return n.Networks, internalResolver{}
	}
	return n.Networks, n.Next
}

var _ netstack.Resolver = (*Names)(nil)

// errInternal is what Names answers without Next: not a name that does not
// exist, but one it will not look up.
var errInternal = errors.New("the container's networks are all internal: names beyond them are not looked up")

// next is Next, or a resolver that answers nothing.
func (n *Names) next() netstack.Resolver {
	_, next := n.now()
	return next
}

type internalResolver struct{}

func (internalResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errInternal
}
func (internalResolver) LookupAddr(context.Context, string) ([]string, error) {
	return nil, errInternal
}
func (internalResolver) LookupCNAME(context.Context, string) (string, error) { return "", errInternal }
func (internalResolver) LookupMX(context.Context, string) ([]*net.MX, error) { return nil, errInternal }
func (internalResolver) LookupTXT(context.Context, string) ([]string, error) { return nil, errInternal }
func (internalResolver) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, errInternal
}

// LookupNetIP gives a guest's name the addresses it has of the family
// network names, ip4, ip6 or ip for both. A guest with none of the family
// has none, as Docker's server answers, and the name goes no further.
func (n *Names) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	networks, next := n.now()
	name := strings.TrimSuffix(host, ".")
	for _, d := range networks {
		if addrs := d.Resolve(name); len(addrs) > 0 {
			return slices.DeleteFunc(slices.Clone(addrs), func(a netip.Addr) bool {
				return network == "ip4" && !a.Is4() || network == "ip6" && !a.Is6()
			}), nil
		}
	}
	return next.LookupNetIP(ctx, network, host)
}

func (n *Names) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	networks, next := n.now()
	if ip, err := netip.ParseAddr(addr); err == nil {
		for _, d := range networks {
			if name, ok := d.NameOf(ip); ok {
				return []string{name + "."}, nil
			}
		}
	}
	return next.LookupAddr(ctx, addr)
}

func (n *Names) LookupCNAME(ctx context.Context, host string) (string, error) {
	return n.next().LookupCNAME(ctx, host)
}

func (n *Names) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	return n.next().LookupMX(ctx, name)
}

func (n *Names) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return n.next().LookupTXT(ctx, name)
}

func (n *Names) LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error) {
	return n.next().LookupSRV(ctx, service, proto, name)
}
