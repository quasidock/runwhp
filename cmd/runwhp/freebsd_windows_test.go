//go:build windows

package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/vmm"
	"github.com/quasidock/runwhp/internal/volume"
)

// TestFreeBSDRefusal: what a FreeBSD container does not have is refused, by
// name, and what it has is not.
func TestFreeBSDRefusal(t *testing.T) {
	mount := func(kind string) func(*runSpec, *networkOptions) {
		return func(s *runSpec, _ *networkOptions) { s.mounts = []mountSpec{{kind: kind, target: "/data"}} }
	}
	for _, c := range []struct {
		what string // in the text; empty if taken
		edit func(*runSpec, *networkOptions)
	}{
		{"", func(*runSpec, *networkOptions) {}},
		{"", func(s *runSpec, n *networkOptions) {
			s.nanoCPUs, s.user, s.groupAdd, n.mode = 4e9, "www", []string{"80"}, "none"
		}},
		{"", mount(guestspec.MountVolume)},
		{"", mount(guestspec.MountTmpfs)},
		{"", mount(guestspec.MountBind)},
		{"through compose", func(s *runSpec, _ *networkOptions) { s.via = "compose" }},
		{"--kernel", func(s *runSpec, _ *networkOptions) { s.kernel = "bzImage" }},
		{"--kernel", func(s *runSpec, _ *networkOptions) { s.layers = []string{"a.ext4"} }},
		{"", func(_ *runSpec, n *networkOptions) { n.networks = []container.Attachment{{}} }},
		{"--network host", func(_ *runSpec, n *networkOptions) { n.mode = container.NetworkHost }},
		{"--network container:NAME", func(_ *runSpec, n *networkOptions) { n.mode = "container:" + strings.Repeat("a", 64) }},
		{"--privileged", func(s *runSpec, _ *networkOptions) { s.privileged = true }},
		{"--cap-add", func(s *runSpec, _ *networkOptions) { s.capAdd = []string{"ALL"} }},
		{"--cap-drop", func(s *runSpec, _ *networkOptions) { s.capDrop = []string{"ALL"} }},
		{"--security-opt", func(s *runSpec, _ *networkOptions) { s.security.NoNewPrivileges = true }},
		{"--security-opt", func(s *runSpec, _ *networkOptions) { s.security.Given = []string{"seccomp=unconfined"} }},
		{"--device-cgroup-rule", func(s *runSpec, _ *networkOptions) { s.deviceCgroupRules = []string{"a"} }},
		// A process in a jail is not PID 1: what docker-init does is done.
		{"", func(s *runSpec, _ *networkOptions) { s.readOnly, s.init = true, true }},
		{"", func(s *runSpec, _ *networkOptions) {
			s.ulimits = []container.Ulimit{{Name: "nofile", Soft: 1, Hard: 2}, {Name: "nproc", Soft: 1, Hard: 1}, {Name: "memlock", Soft: -1, Hard: -1}}
		}},
		{"--shm-size", func(s *runSpec, _ *networkOptions) { s.shmSize = 1 }},
		{"--sysctl", func(s *runSpec, _ *networkOptions) { s.sysctls = map[string]string{"a": "1"} }},
		{"--ulimit rtprio", func(s *runSpec, _ *networkOptions) { s.ulimits = []container.Ulimit{{Name: "rtprio"}} }},
		{"--pids-limit", func(s *runSpec, _ *networkOptions) { s.pidsLimit = 1 }},
		{"a fraction of a CPU", func(s *runSpec, _ *networkOptions) { s.nanoCPUs = 15e8 }},
		{"--storage-opt size", func(s *runSpec, _ *networkOptions) { s.storageSize = 1 << 30 }},
		{"--volumes-from", func(s *runSpec, _ *networkOptions) { s.volumesFrom = []string{"c"} }},
		{"/data: FreeBSD containers do not take the host's sockets", mount(guestspec.MountSocket)},
		{"/data: FreeBSD containers do not share volumes", func(s *runSpec, _ *networkOptions) {
			s.mounts = []mountSpec{{kind: guestspec.MountVolume, target: "/data", shared: true}}
		}},
	} {
		s, n := &runSpec{storageSize: defaultDiskSize}, networkOptions{enabled: true}
		c.edit(s, &n)
		err := freebsdRefusal(s, n)
		if c.what == "" && err != nil || c.what != "" && (err == nil || !strings.Contains(err.Error(), c.what) || !strings.Contains(err.Error(), "FreeBSD containers")) {
			t.Errorf("want %q refused: %v", c.what, err)
		}
	}
}

func TestWantsFreeBSD(t *testing.T) {
	for _, c := range []struct {
		p    *ocispec.Platform
		want bool
	}{{nil, false}, {&ocispec.Platform{OS: "linux", Architecture: "amd64"}, false}, {&ocispec.Platform{OS: "freebsd", Architecture: "amd64"}, true}} {
		if got := (&runSpec{platform: c.p}).wantsFreeBSD(); got != c.want {
			t.Errorf("%v: %v", c.p, got)
		}
	}
	cfg := &container.Config{Memory: 7}
	if setFreeBSD(cfg, &runSpec{}); cfg.Memory != 7 {
		t.Errorf("-m gives %d", cfg.Memory)
	}
	if setFreeBSD(cfg, &runSpec{memoryDefault: true}); cfg.Memory != vmm.FreeBSDMemory {
		t.Errorf("without -m: %d", cfg.Memory)
	}
}

// TestUFSVolumeOptions: a volume made for FreeBSD containers has a size, as
// others of a type have not.
func TestUFSVolumeOptions(t *testing.T) {
	for _, c := range []struct {
		opts map[string]string
		size int64
		want string // in the error
	}{
		{map[string]string{"type": "ufs"}, defaultDiskSize, ""},
		{map[string]string{"type": "ufs", "size": "2g"}, 2 << 30, ""},
		{map[string]string{"type": "ufs", "shared": "true"}, 0, "one FreeBSD container at a time"},
		{map[string]string{"type": "ufs", "o": "ro"}, 0, `invalid option: "o"`},
		{map[string]string{"type": "tmpfs", "device": "tmpfs", "size": "2g"}, 0, "quota size requested"},
		{map[string]string{"type": "tmpfs", "device": "tmpfs", "shared": "true"}, 0, "is shared already"},
	} {
		o, err := volumeOptions(c.opts)
		if c.want != "" {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v: %v, want %q", c.opts, err, c.want)
			}
		} else if err != nil || o.Size != c.size || volume.KindOf(o.Driver) != volume.KindUFS || o.Driver["size"] != "" {
			t.Errorf("%v: %+v, %v", c.opts, o, err)
		}
	}
}

// TestUFSVolumeShown: system df counts a volume for FreeBSD containers, as
// it does others with a disk, and not those Docker's leaves out; the Engine
// API gives its size.
func TestUFSVolumeShown(t *testing.T) {
	root := t.TempDir()
	store := volume.Open(root)
	for name, opts := range map[string]map[string]string{"ext": nil, "bsd": {"type": "ufs"}, "mem": {"type": "tmpfs", "device": "tmpfs"}} {
		if _, err := store.CreateOpts(name, volume.Options{Size: 2 << 30, Driver: opts}); err != nil {
			t.Fatal(err)
		}
	}
	u, err := gc.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	dfVolumes(u)
	var names []string
	for _, v := range u.Volumes {
		names = append(names, v.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"bsd", "ext"}) {
		t.Errorf("system df counts %v", names)
	}
	v, err := store.Get("bsd")
	if err != nil {
		t.Fatal(err)
	}
	if got := dockerVolume(v).Options; !maps.Equal(got, map[string]string{"type": "ufs", "size": "2GiB"}) {
		t.Errorf("the API's options: %v", got)
	}
}
