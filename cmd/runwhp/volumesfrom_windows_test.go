package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestParseVolumesFrom(t *testing.T) {
	for in, want := range map[string]struct {
		ref string
		ro  bool
	}{"dc": {"dc", false}, "dc:ro": {"dc", true}, "dc:rw": {"dc", false}} {
		ref, ro, err := parseVolumesFrom(in)
		if err != nil || ref != want.ref || ro != want.ro {
			t.Errorf("%q = %q, %v, %v", in, ref, ro, err)
		}
	}
	if _, _, err := parseVolumesFrom("dc:bogus"); err == nil || err.Error() != "invalid mode: bogus" {
		t.Errorf("bogus: %v", err)
	}
}

// volumesFromSpecs gives what Docker gives (testdata/docker29/b-vf.txt):
// binds, read-only ones staying so; volumes, named and anonymous; sockets;
// not tmpfs; :ro making all read-only; the container's own mounts winning
// by target; and refuses a --rm source's anonymous volume.
func TestVolumesFromSpecs(t *testing.T) {
	root := t.TempDir()
	store := container.Open(root)
	mk := func(name string, edit func(*container.Config)) {
		cfg := &container.Config{Version: container.ConfigVersion, ID: container.NewID(), Created: time.Now().UTC(), Args: []string{"true"}}
		edit(cfg)
		if _, err := store.Create(cfg, name); err != nil {
			t.Fatal(err)
		}
	}
	mk("dc", func(cfg *container.Config) {
		cfg.Shares = []container.Share{
			{Path: `C:\src`, Target: "/src"},
			{Path: `C:\ro`, Target: "/ro", ReadOnly: true},
			{Path: `C:\cache`, Target: "/cache", Delegated: true},
		}
		cfg.Volumes = []container.Volume{{Name: "named"}, {Name: "0123anon", Anonymous: true}}
		cfg.Mounts = []guestspec.Mount{
			{Target: "/src", Share: 0},
			{Target: "/ro", Share: 1, ReadOnly: true},
			{Target: "/cache", Share: 0, Delegated: true},
			{Kind: guestspec.MountVolume, Target: "/named", Volume: 0, Name: "named"},
			{Kind: guestspec.MountVolume, Target: "/anon", Volume: 1, Name: "0123anon"},
			{Kind: guestspec.MountSocket, Target: "/var/run/docker.sock", Source: "/var/run/docker.sock", Pipe: `\\.\pipe\x`, File: true},
			{Kind: guestspec.MountTmpfs, Target: "/tmp/t"},
		}
	})
	mk("rmsrc", func(cfg *container.Config) {
		cfg.Mounts = []guestspec.Mount{{Kind: guestspec.MountAnon, Target: "/scratch"}}
	})
	mk("builder", func(cfg *container.Config) {
		cfg.Volumes = []container.Volume{{Name: "bk", Exclusive: true}}
		cfg.Mounts = []guestspec.Mount{{Kind: guestspec.MountVolume, Target: "/var/lib/buildkit", Volume: 0}}
	})

	got, err := volumesFromSpecs(store, []string{"dc"}, []mountSpec{{kind: guestspec.MountVolume, target: "/named"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []mountSpec{
		{kind: guestspec.MountBind, source: `C:\src`, target: "/src"},
		{kind: guestspec.MountBind, source: `C:\ro`, target: "/ro", readOnly: true},
		{kind: guestspec.MountBind, source: `C:\cache`, target: "/cache", delegated: true},
		{kind: guestspec.MountVolume, source: "0123anon", target: "/anon"},
		{kind: guestspec.MountSocket, source: "/var/run/docker.sock", pipe: `\\.\pipe\x`, target: "/var/run/docker.sock"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	got, err = volumesFromSpecs(store, []string{"dc:ro"}, nil)
	if err != nil || len(got) != 6 {
		t.Fatalf("dc:ro: %+v, %v", got, err)
	}
	for _, m := range got {
		if !m.readOnly {
			t.Errorf("dc:ro: %s is not read-only", m.target)
		}
	}
	for ref, want := range map[string]string{
		"nosuch":  "No such container: nosuch",
		"rmsrc":   "--volumes-from rmsrc: its anonymous volume at /scratch is a directory in its writable layer",
		"builder": "--volumes-from builder: its volume bk at /var/lib/buildkit is its own",
		"dc:x":    "invalid mode: x",
	} {
		if _, err := volumesFromSpecs(store, []string{ref}, nil); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ref, err, want)
		}
	}
}
