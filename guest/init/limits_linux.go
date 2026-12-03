//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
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

// limitedArg0 is the name init runs itself by to become a process with
// limits of its own, whose command and arguments follow it.
const limitedArg0 = "runwhp-limited"

// limited is fork for a process with the limits given.
//
// A process's limits can be set only once it is there, and Go's fork
// returns once it has exec'd. So what it execs is init itself, already the
// process's user and as confined as it is, which waits for init to set its
// limits, and then execs the command. It costs some milliseconds.
func limited(fork forkExec, limits []guestspec.Rlimit) forkExec {
	return func(exe string, args []string, attr *syscall.ProcAttr) (int, error) {
		// Blocking pipes, which os.Pipe's are not.
		var ready, failed [2]int
		if err := syscall.Pipe2(ready[:], syscall.O_CLOEXEC); err != nil {
			return 0, err
		}
		defer syscall.Close(ready[1])
		if err := syscall.Pipe2(failed[:], syscall.O_CLOEXEC); err != nil {
			syscall.Close(ready[0])
			return 0, err
		}
		defer syscall.Close(failed[0])
		own := *attr
		own.Files = append(append([]uintptr(nil), attr.Files...), uintptr(ready[0]), uintptr(failed[1]))
		pid, err := fork("/proc/self/exe", append([]string{limitedArg0, exe}, args...), &own)
		syscall.Close(ready[0])
		syscall.Close(failed[1])
		if err != nil {
			return 0, err
		}
		// The reaper collects the process if it ends here: nobody waits
		// for it.
		//
		// It says when it is there, since Go raises its limit on open files
		// as it starts, over any that were set by then.
		var b [4]byte
		if n, _ := syscall.Read(failed[0], b[:1]); n != 1 {
			return 0, fmt.Errorf("setting the process's limits: it ended first")
		}
		if err := setLimits(pid, limits); err != nil {
			syscall.Kill(pid, syscall.SIGKILL)
			return 0, err
		}
		if _, err := syscall.Write(ready[1], []byte{1}); err != nil {
			return 0, fmt.Errorf("setting the process's limits: %w", err)
		}
		// Its end of the pipe closes as it execs the command.
		if n, _ := syscall.Read(failed[0], b[:]); n == len(b) {
			return 0, syscall.Errno(binary.LittleEndian.Uint32(b[:]))
		}
		return pid, nil
	}
}

// setLimits sets the limits of process pid. Those on open files are init's
// for its children if limits has none: Go raised the process's own as it
// started.
func setLimits(pid int, limits []guestspec.Rlimit) error {
	if err := unix.Prlimit(pid, unix.RLIMIT_NOFILE, &openFiles, nil); err != nil {
		return fmt.Errorf("setting the limit on open files: %w", err)
	}
	for _, l := range limits {
		if err := unix.Prlimit(pid, l.Type, &unix.Rlimit{Cur: l.Soft, Max: l.Hard}, nil); err != nil {
			return fmt.Errorf("setting resource limit %d to %d:%d: %w", l.Type, l.Soft, l.Hard, err)
		}
	}
	return nil
}

// runLimited is limited's process: it execs its arguments once init has set
// its limits, and tells init should it fail to.
func runLimited() {
	const readyFD, failedFD = 3, 4 // after the standard streams
	unix.CloseOnExec(readyFD)
	unix.CloseOnExec(failedFD)
	if len(os.Args) < 3 {
		os.Exit(guestspec.ExitRuntime)
	}
	// Everything is ready before the limits are, so that what Go does needs
	// nothing they may forbid. syscall.Exec would put back the limit on
	// open files this process was started with.
	exe, err := syscall.BytePtrFromString(os.Args[1])
	argv, err2 := syscall.SlicePtrFromStrings(os.Args[2:])
	envv, err3 := syscall.SlicePtrFromStrings(os.Environ())
	if err != nil || err2 != nil || err3 != nil {
		os.Exit(guestspec.ExitRuntime)
	}
	var b [4]byte
	syscall.Write(failedFD, b[:1])
	if n, err := syscall.Read(readyFD, b[:1]); n != 1 || err != nil {
		os.Exit(guestspec.ExitRuntime) // init gave it up
	}
	_, _, errno := syscall.RawSyscall(syscall.SYS_EXECVE, uintptr(unsafe.Pointer(exe)),
		uintptr(unsafe.Pointer(&argv[0])), uintptr(unsafe.Pointer(&envv[0])))
	binary.LittleEndian.PutUint32(b[:], uint32(errno))
	syscall.Write(failedFD, b[:])
	os.Exit(guestspec.ExitRuntime)
}
