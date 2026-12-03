//go:build linux

package main

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// openFiles are the container's processes' limits on open files, as
// Docker's daemon gives them, rather than the kernel's 4096 at most, which
// a container's root, without CAP_SYS_RESOURCE, could not raise.
var openFiles = unix.Rlimit{Cur: 1024, Max: 1 << 20}

// raiseLimits raises init's own limits, which what it starts inherits, to
// those of Docker's containers. Init itself may have as many files open as
// the container's processes may ask for: see withOpenFiles.
func raiseLimits() {
	// Setting the limit also has Go's fork no longer put back the one init
	// was started with.
	if err := syscall.Setrlimit(unix.RLIMIT_NOFILE, &syscall.Rlimit{Cur: openFiles.Max, Max: openFiles.Max}); err != nil {
		logf("raising the limit on open files: %v", err)
	}
	// The kernel's limit on root's processes depends on the guest's memory.
	if err := unix.Setrlimit(unix.RLIMIT_NPROC, &unix.Rlimit{Cur: unix.RLIM_INFINITY, Max: unix.RLIM_INFINITY}); err != nil {
		logf("lifting the limit on processes: %v", err)
	}
}

// withOpenFiles runs fork, which starts a process, while init's limits on
// open files are those the process is to have: it inherits them. What init
// opens meanwhile fails only if it has a thousand files open already.
func withOpenFiles(fork func() (int, error)) (int, error) {
	if err := setOpenFiles(openFiles.Cur); err != nil {
		logf("the limit on open files: %v", err)
	}
	defer setOpenFiles(openFiles.Max)
	return fork()
}

func setOpenFiles(soft uint64) error {
	lim := unix.Rlimit{Cur: soft, Max: openFiles.Max}
	return unix.Prlimit(0, unix.RLIMIT_NOFILE, &lim, nil)
}
