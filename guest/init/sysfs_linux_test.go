//go:build linux

package main

import (
	"errors"
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// init's own sysfs is a sysfs, of a network namespace with nothing but a
// loopback, and init can write to it.
func TestMountPrivateSys(t *testing.T) {
	root, err := mountPrivateSys()
	if errors.Is(err, unix.EPERM) {
		t.Skip("no namespaces here")
	} else if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(root)
	var st unix.Statfs_t
	if err := unix.Fstatfs(root, &st); err != nil || st.Type != unix.SYSFS_MAGIC {
		t.Errorf("statfs: type %#x, %v", st.Type, err)
	}
	fd, err := unix.Openat(root, "class/net", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := os.NewFile(uintptr(fd), "class/net")
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil || !slices.Equal(names, []string{"lo"}) {
		t.Errorf("class/net: %q, %v", names, err)
	}
	if fd, err := unix.Openat(root, "kernel/rcu_expedited", unix.O_WRONLY|unix.O_CLOEXEC, 0); err != nil {
		t.Errorf("opening for writing: %v", err)
	} else {
		unix.Close(fd)
	}
}
