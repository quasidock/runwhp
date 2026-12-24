//go:build windows

package vmm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volume"
)

// TestFreeBSDShares opens the folders of a container with plain shares, a
// delegated one, which Mounts numbers from 0 again, and volumes, one of
// them a folder: init has one file system with all of them.
func TestFreeBSDShares(t *testing.T) {
	root, a, b, d, v := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(b, "f"), nil, 0o644)
	store := volume.Open(root)
	if _, err := store.CreateOpts("disk", volume.Options{Size: 1 << 30, Driver: map[string]string{"type": volume.KindUFS}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateOpts("folder", volume.Options{Driver: map[string]string{"type": "none", "o": "bind,ro", "device": v}}); err != nil {
		t.Fatal(err)
	}
	cfg := &container.Config{
		Shares:  []container.Share{{Path: a}, {Path: d, Delegated: true}, {Path: filepath.Join(b, "f"), File: true, ReadOnly: true}},
		Volumes: []container.Volume{{Name: "disk"}, {Name: "folder"}, {Name: "missing"}},
		Mounts: []guestspec.Mount{
			{Target: "/a", Share: 0}, {Target: "/d", Share: 0, Delegated: true}, {Target: "/f", Share: 1, File: true, ReadOnly: true},
			{Target: "/disk", Kind: guestspec.MountVolume, Volume: 0}, {Target: "/folder", Kind: guestspec.MountVolume, Volume: 1}, {Target: "/t", Kind: guestspec.MountTmpfs},
		},
	}
	s, err := openFreeBSDShares(root, cfg, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close(t.Logf)
	if len(s.bound) != 1 || !s.bound[1] {
		t.Errorf("the volumes that are folders: %v", s.bound)
	}
	want := map[string]guestspec.Mount{
		"/a": {Share: 0}, "/f": {Share: 1, File: true, ReadOnly: true}, "/d": {Share: 2}, "/folder": {Share: 3, ReadOnly: true, CopyUp: true},
	}
	for _, m := range s.mounts {
		w, ok := want[m.Target]
		if !ok {
			if m.Kind == guestspec.MountBind {
				t.Errorf("%s is a host folder", m.Target)
			}
			continue
		}
		if m.Kind != guestspec.MountBind || m.Share != w.Share || m.File != w.File || m.ReadOnly != w.ReadOnly || m.CopyUp != w.CopyUp || m.Delegated {
			t.Errorf("%s is %+v, want %+v", m.Target, m, w)
		}
	}
	if cfg.Mounts[1].Share != 0 || !cfg.Mounts[1].Delegated {
		t.Error("the container's configuration changed")
	}

	none, err := openFreeBSDShares(root, &container.Config{Mounts: cfg.Mounts[5:]}, t.Logf)
	if err != nil || none.fs != nil || len(none.mounts) != 1 {
		t.Errorf("without folders: %+v, %v", none, err)
	}
	none.close(t.Logf)
}
