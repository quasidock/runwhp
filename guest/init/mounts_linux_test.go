//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestShareSource(t *testing.T) {
	for _, c := range []struct {
		m    guestspec.Mount
		want string
	}{
		{guestspec.Mount{Kind: guestspec.MountBind, Share: 0}, "/shares/0"},
		{guestspec.Mount{Kind: guestspec.MountBind, Share: 3}, "/shares/3"},
		{guestspec.Mount{Kind: guestspec.MountBind, Share: 0, Delegated: true}, "/shares-delegated/0"},
		{guestspec.Mount{Kind: guestspec.MountBind, Share: 2, Delegated: true}, "/shares-delegated/2"},
	} {
		if got := shareSource(c.m); got != c.want {
			t.Errorf("shareSource(%+v) = %s, want %s", c.m, got, c.want)
		}
	}
}

// A bind of /lib/modules, or below it, is an empty read-only tmpfs; for
// /lib/modules itself, with the kernel's release in it.
func TestMountModules(t *testing.T) {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		t.Fatal(err)
	}
	release := unix.ByteSliceToString(u.Release[:])
	for _, c := range []struct {
		path string
		want []string
	}{
		{"/lib/modules", []string{release}},
		{"/lib/modules/6.18.64/kernel", nil},
	} {
		dir := t.TempDir()
		if err := mountModules(dir, c.path); errors.Is(err, syscall.EPERM) {
			t.Skip("no mounts here")
		} else if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { syscall.Unmount(dir, syscall.MNT_DETACH) })
		var names []string
		entries, err := os.ReadDir(dir)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if err != nil || !slices.Equal(names, c.want) {
			t.Errorf("%s: %q, %v", c.path, names, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o644); !errors.Is(err, syscall.EROFS) {
			t.Errorf("%s: writing: %v", c.path, err)
		}
	}
}
