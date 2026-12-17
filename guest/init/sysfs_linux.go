//go:build linux

package main

import (
	"os"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// The container's /sys is the same sysfs as init's: the kernel has one
// sysfs for each network namespace, and the container's is the guest's. A
// container with CAP_SYS_ADMIN may remount it read-only, as kind's nodes
// do for systemd (mount -o remount,ro /sys), which makes that sysfs
// read-only for everyone in the guest; and the kernel refuses the remount,
// with EBUSY, while a file of it is open for writing, as init keeps some.
//
// So for such a container init writes through a sysfs of its own, from a
// network namespace made for it and mounted nowhere: the container's
// remount then succeeds, and as in Docker, where each container has a
// network namespace and a sysfs of its own, touches only what the
// container sees.
var initSys struct {
	once    sync.Once
	private bool // init writes through a sysfs of its own
	fd      int  // that sysfs's root, or -1
}

// mayRemountSys reports whether spec's container has CAP_SYS_ADMIN, with
// which it could remount its /sys.
func mayRemountSys(spec *guestspec.Spec) bool {
	return spec.Privileged || spec.Caps == nil || *spec.Caps&(1<<unix.CAP_SYS_ADMIN) != 0
}

// usePrivateSys has init write through a sysfs of its own if spec's
// container may remount its /sys. It is called before init writes to
// sysfs, and makes that sysfs meanwhile.
func usePrivateSys(spec *guestspec.Spec) {
	if !mayRemountSys(spec) {
		return
	}
	initSys.private = true
	go privateSys()
}

// privateSys is init's own sysfs's root, made at the first call; -1 if it
// could not be made, and init writes through the container's.
func privateSys() int {
	initSys.once.Do(func() {
		fd, err := mountPrivateSys()
		if err != nil {
			logf("a sysfs of init's own: %v; init writes through the container's", err)
			fd = -1
		}
		initSys.fd = fd
	})
	return initSys.fd
}

// mountPrivateSys mounts a sysfs nowhere, for a network namespace of its
// own, and returns its root. The kernel ties a sysfs to the network
// namespace of the thread that opens it: that thread unshares one, and
// is never used again, since the goroutine ends with it locked.
func mountPrivateSys() (int, error) {
	type result struct {
		fd  int
		err error
	}
	c := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			c <- result{-1, err}
			return
		}
		fs, err := unix.Fsopen("sysfs", unix.FSOPEN_CLOEXEC)
		if err != nil {
			c <- result{-1, err}
			return
		}
		defer unix.Close(fs)
		if err := unix.FsconfigCreate(fs); err != nil {
			c <- result{-1, err}
			return
		}
		fd, err := unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV|unix.MOUNT_ATTR_NOEXEC)
		c <- result{fd, err}
	}()
	r := <-c
	return r.fd, r.err
}

// sysOpen opens name, a path in sysfs, for init to write to, or for
// O_PATH: in init's own sysfs if it has one, else in the initramfs's /sys.
func sysOpen(name string, flags int) (int, error) {
	if initSys.private {
		if root := privateSys(); root >= 0 {
			return unix.Openat(root, name, flags|unix.O_CLOEXEC, 0)
		}
	}
	return unix.Open("/sys/"+name, flags|unix.O_CLOEXEC, 0)
}

// openToWrite opens path for init to write to; a path in sysfs in init's
// own sysfs, if it has one.
func openToWrite(path string) (*os.File, error) {
	name, ok := strings.CutPrefix(path, "/sys/")
	if !ok {
		return os.OpenFile(path, os.O_WRONLY, 0)
	}
	fd, err := sysOpen(name, unix.O_WRONLY)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
