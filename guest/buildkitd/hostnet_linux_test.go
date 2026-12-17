//go:build linux

package main

import (
	"context"
	"net/netip"
	"testing"

	resourcestypes "github.com/moby/buildkit/executor/resources/types"
	"github.com/moby/buildkit/util/network"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

type fakeProvider struct{ sets int }

func (f *fakeProvider) New(context.Context, string, network.NamespaceOptions) (network.Namespace, error) {
	return &fakeNamespace{f}, nil
}
func (f *fakeProvider) Close() error { return nil }

type fakeNamespace struct{ p *fakeProvider }

func (n *fakeNamespace) Set(*specs.Spec) error                          { n.p.sets++; return nil }
func (n *fakeNamespace) Close() error                                   { return nil }
func (n *fakeNamespace) Sample() (*resourcestypes.NetworkSample, error) { return nil, nil }

// TestHostNetProvider moves a network=host step's cgroup below the one
// with the programs, once the host provider has set its network; a
// systemd path, or programs that failed, leave it.
func TestHostNetProvider(t *testing.T) {
	for _, c := range []struct {
		parent, path, want string
	}{
		{hostNetCgroup, "/buildkit/abc", "/runwhp-hostnet/buildkit/abc"},
		{hostNetCgroup, "/parent/buildkit/abc", "/runwhp-hostnet/parent/buildkit/abc"},
		{hostNetCgroup, "system.slice:buildkit:abc", "system.slice:buildkit:abc"},
		{"", "/buildkit/abc", "/buildkit/abc"},
	} {
		f := &fakeProvider{}
		p := newHostNetProvider(f, netip.MustParseAddr("10.0.2.2"))
		p.once.Do(func() { p.parent = c.parent })
		ns, err := p.New(context.Background(), "buildkitsandbox", network.NamespaceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		s := &specs.Spec{Linux: &specs.Linux{CgroupsPath: c.path}}
		if err := ns.Set(s); err != nil {
			t.Fatal(err)
		}
		if s.Linux.CgroupsPath != c.want || f.sets != 1 {
			t.Errorf("%q under %q: %q, %d sets; want %q", c.path, c.parent, s.Linux.CgroupsPath, f.sets, c.want)
		}
	}
}
