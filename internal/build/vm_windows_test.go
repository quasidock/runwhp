package build

import (
	"slices"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// TestProcessHostNetwork puts a host step's guest on the host network.
func TestProcessHostNetwork(t *testing.T) {
	v := &VM{Root: t.TempDir()}
	for _, c := range []struct {
		p    Process
		mode string
	}{
		{Process{Network: true, HostNetwork: true}, container.NetworkHost},
		{Process{Network: true}, ""},
		{Process{HostNetwork: true}, ""},
	} {
		cfg := &container.Config{}
		if err := v.process(cfg, &c.p); err != nil {
			t.Fatal(err)
		}
		if cfg.NetworkMode != c.mode || cfg.Network != c.p.Network {
			t.Errorf("%+v: network %v, mode %q, want %q", c.p, cfg.Network, cfg.NetworkMode, c.mode)
		}
	}
}

// TestProcessMounts maps a step's layers, rw bind and seeded cache mounts
// to the guest's: a layer the root has keeps its number, others follow it,
// once; the host's files are never written.
func TestProcessMounts(t *testing.T) {
	dir := t.TempDir()
	v := &VM{Root: t.TempDir()}
	cfg := &container.Config{Layers: []string{"a", "b"}}
	err := v.process(cfg, &Process{Mounts: []Mount{
		{Kind: "layers", Target: "/l", Source: "/x", Layers: []string{"a", "c", "c"}, ReadOnly: true},
		{Kind: "bind", Target: "/rw", Source: dir},
		{Kind: "cache", Target: "/c/d", ID: "seeded-1", VolumeRoot: dir, Seed: &Mount{Kind: "layers", Source: "/", Layers: []string{"c", "d"}, ReadOnly: true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.ExtraLayers, []string{"c", "d"}) {
		t.Errorf("extra layers %q", cfg.ExtraLayers)
	}
	byTarget := map[string]guestspec.Mount{}
	for _, m := range cfg.Mounts {
		byTarget[m.Target] = m
	}
	if m := byTarget["/l"]; m.Kind != guestspec.MountLayers || !slices.Equal(m.Layers, []int{0, 2}) || m.Path != "/x" || !m.ReadOnly || m.Discard {
		t.Errorf("layers: %+v", m)
	}
	if m := byTarget["/rw"]; m.Kind != guestspec.MountBind || m.ReadOnly || !m.Discard || len(cfg.Shares) != 1 || !cfg.Shares[0].ReadOnly {
		t.Errorf("rw bind: %+v, shares %+v", m, cfg.Shares)
	}
	m := byTarget["/c/d"]
	if m.Kind != guestspec.MountVolume || m.Init == nil || m.Init.Seed == nil || !slices.Equal(m.Init.Seed.Layers, []int{2, 3}) || m.Init.Seed.Target != "" {
		t.Errorf("seeded cache: %+v", m)
	}
	if len(cfg.Volumes) != 1 || cfg.Volumes[0].Root != dir {
		t.Errorf("volumes %+v", cfg.Volumes)
	}
}
