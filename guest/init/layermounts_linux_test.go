//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// TestStackLayers stacks layers for MountLayers mounts as init does, at
// /layers and /layermounts: it needs root, and a machine to itself, as in
// a privileged container.
func TestStackLayers(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("RUNWHP_INIT_MOUNT_TESTS") != "1" {
		t.Skip("needs root and RUNWHP_INIT_MOUNT_TESTS=1, in a privileged container")
	}
	for i, files := range []map[string]string{{"a": "0", "d/x": "x0"}, {"a": "1", "f": "f"}} {
		os.RemoveAll(layerDir(i))
		for name, data := range files {
			p := filepath.Join(layerDir(i), name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(data), 0o644)
		}
	}
	os.Symlink("/d", filepath.Join(layerDir(1), "ln"))
	spec := &guestspec.Spec{Layers: 1, ExtraLayers: 1, Mounts: []guestspec.Mount{
		{Kind: guestspec.MountLayers, Target: "/one", Layers: []int{1}, Path: "/a", ReadOnly: true},
		{Kind: guestspec.MountLayers, Target: "/both", Layers: []int{0, 1}, Path: "/", ReadOnly: true},
		{Kind: guestspec.MountLayers, Target: "/rw", Layers: []int{1}, Path: "/", Discard: true},
		{Kind: guestspec.MountLayers, Target: "/link", Layers: []int{0, 1}, Path: "/ln/x", ReadOnly: true},
		{Kind: guestspec.MountLayers, Target: "/none", Path: "/"},
		{Kind: guestspec.MountVolume, Target: "/cache", Init: &guestspec.MountInit{Seed: &guestspec.Mount{Kind: guestspec.MountLayers, Layers: []int{0}, Path: "/d"}}},
	}}
	t.Cleanup(func() {
		for _, d := range []string{"1", "2", "3", "4", "seed-5", "2.rw"} {
			syscall.Unmount(filepath.Join(layerMountsDir, d), syscall.MNT_DETACH)
		}
	})
	if err := prepareLayerMounts(spec); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	if p := layerSources[0]; p != filepath.Join(layerDir(1), "a") || !spec.Mounts[0].File {
		t.Errorf("one layer: %s, file %v", p, spec.Mounts[0].File)
	}
	if p := layerSources[1]; read(filepath.Join(p, "a")) != "1" || read(filepath.Join(p, "d/x")) != "x0" || spec.Mounts[1].File {
		t.Errorf("two layers: a %q, d/x %q", read(filepath.Join(p, "a")), read(filepath.Join(p, "d/x")))
	}
	p := layerSources[2]
	if err := os.WriteFile(filepath.Join(p, "a"), []byte("written"), 0o644); err != nil {
		t.Fatalf("writing to a stack that takes writes: %v", err)
	}
	if read(filepath.Join(p, "a")) != "written" || read(filepath.Join(layerDir(1), "a")) != "1" {
		t.Errorf("writes: stack %q, layer %q", read(filepath.Join(p, "a")), read(filepath.Join(layerDir(1), "a")))
	}
	if p := layerSources[3]; read(p) != "x0" || !spec.Mounts[3].File {
		t.Errorf("an absolute link in the stack: %s %q", p, read(p))
	}
	if p := layerSources[4]; p == "" {
		t.Errorf("no layers: %q", p)
	} else if ents, _ := os.ReadDir(p); len(ents) != 0 {
		t.Errorf("no layers: %d entries", len(ents))
	}
	if p := layerSources[-6]; read(filepath.Join(p, "x")) != "x0" {
		t.Errorf("seed: %s", p)
	}

	spec.Mounts = []guestspec.Mount{{Kind: guestspec.MountLayers, Target: "/m", Layers: []int{0}, Path: "/nope"}}
	if err := prepareLayerMounts(spec); err == nil || !strings.Contains(err.Error(), `"/nope": not found`) {
		t.Errorf("a missing path: %v", err)
	}
}

// TestDiscardWrites keeps a rw bind's writes from its source.
func TestDiscardWrites(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("RUNWHP_INIT_MOUNT_TESTS") != "1" {
		t.Skip("needs root and RUNWHP_INIT_MOUNT_TESTS=1, in a privileged container")
	}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "f"), []byte("src"), 0o640)
	dir, err := discardWrites(src, 90, false)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(dir, syscall.MNT_DETACH)
	os.WriteFile(filepath.Join(dir, "f"), []byte("new"), 0o640)
	os.WriteFile(filepath.Join(dir, "g"), []byte("new"), 0o640)
	if b, _ := os.ReadFile(filepath.Join(src, "f")); string(b) != "src" {
		t.Errorf("the source's f: %q", b)
	}
	if _, err := os.Stat(filepath.Join(src, "g")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the source has g: %v", err)
	}
	file, err := discardWrites(filepath.Join(src, "f"), 91, true)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(filepath.Dir(file), syscall.MNT_DETACH)
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("the file's copy: %v %v", fi, err)
	}
}

// TestStackDetached stacks directories in an overlay mounted nowhere, as
// the image op serves an image's layers.
func TestStackDetached(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("RUNWHP_INIT_MOUNT_TESTS") != "1" {
		t.Skip("needs root and RUNWHP_INIT_MOUNT_TESTS=1, in a privileged container")
	}
	top, bottom := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(bottom, "a"), []byte("bottom"), 0o644)
	os.WriteFile(filepath.Join(bottom, "b"), []byte("b"), 0o644)
	os.WriteFile(filepath.Join(top, "a"), []byte("top"), 0o644)
	openImageLowers([]string{top, bottom})
	defer func() { imageLowerFDs = nil }()
	var paths []string
	for _, fd := range imageLowerFDs {
		paths = append(paths, "/proc/self/fd/"+strconv.Itoa(fd))
	}
	mfd, err := stackDetached(paths)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(mfd)
	dir := "/proc/self/fd/" + strconv.Itoa(mfd)
	a, _ := os.ReadFile(filepath.Join(dir, "a"))
	b, _ := os.ReadFile(filepath.Join(dir, "b"))
	if string(a) != "top" || string(b) != "b" {
		t.Errorf("a %q, b %q", a, b)
	}
}
