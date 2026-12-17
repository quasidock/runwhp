//go:build linux

package main

import (
	"context"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/moby/buildkit/util/bklog"
	"github.com/moby/buildkit/util/network"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/quasidock/runwhp/internal/hostnet"
)

// hostNetCgroup is the cgroup, below the builder's own, that network=host
// steps run in: it carries the programs that send their loopback to the
// host's, which its descendants inherit.
const hostNetCgroup = "/runwhp-hostnet"

// hostNetProvider runs network=host steps as BuildKit's host provider
// does, on the guest's own network, but in a cgroup under hostNetCgroup,
// so that a connect or send to a loopback port no socket of the guest's
// listens on reaches the host's, as it would on Docker's host network.
// Other steps keep the guest's network as it is.
type hostNetProvider struct {
	network.Provider
	gateway netip.Addr
	root    string // the cgroup2 mount

	once   sync.Once
	parent string // hostNetCgroup, or "" if its programs failed
}

func newHostNetProvider(p network.Provider, gateway netip.Addr) *hostNetProvider {
	return &hostNetProvider{Provider: p, gateway: gateway, root: "/sys/fs/cgroup"}
}

func (p *hostNetProvider) New(ctx context.Context, hostname string, opt network.NamespaceOptions) (network.Namespace, error) {
	ns, err := p.Provider.New(ctx, hostname, opt)
	if err != nil {
		return nil, err
	}
	return &hostNetNamespace{Namespace: ns, p: p}, nil
}

// cgroup makes hostNetCgroup and attaches its programs, the first time a
// step asks: "" if they cannot be, and steps then run as BuildKit's own.
func (p *hostNetProvider) cgroup() string {
	p.once.Do(func() {
		dir := filepath.Join(p.root, hostNetCgroup)
		if err := os.Mkdir(dir, 0o755); err != nil && !os.IsExist(err) {
			bklog.L.Warnf("network=host steps' loopback stays the guest's: %v", err)
			return
		}
		l, err := hostnet.Load(dir, hostnet.Params{Gateway: p.gateway}, false, true)
		if err != nil {
			bklog.L.Warnf("network=host steps' loopback stays the guest's: %v", err)
			return
		}
		// The cgroup holds the programs, for the builder's life.
		l.Close()
		p.parent = hostNetCgroup
	})
	return p.parent
}

type hostNetNamespace struct {
	network.Namespace
	p *hostNetProvider
}

// Set moves the step into hostNetCgroup, once BuildKit has given it its
// cgroup and the host provider the guest's network.
func (n *hostNetNamespace) Set(s *specs.Spec) error {
	if err := n.Namespace.Set(s); err != nil {
		return err
	}
	if s.Linux == nil || !strings.HasPrefix(s.Linux.CgroupsPath, "/") {
		return nil // none, or systemd's slice:prefix:name
	}
	if parent := n.p.cgroup(); parent != "" {
		s.Linux.CgroupsPath = path.Join(parent, s.Linux.CgroupsPath)
	}
	return nil
}
