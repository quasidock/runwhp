//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Init starts the container's processes with a fork of its own, rather than
// syscall.ForkExec, for what Go's child cannot do between taking the
// process's user and exec'ing it: setting its limits, and installing a
// seccomp filter while it still has the capabilities to, as runc does. It
// is Go's child otherwise, for what init asks of it.

// The runtime's hooks around a fork, which syscall.ForkExec calls, and
// which the runtime lets other packages, gvisor's among them, call too.
//
//go:linkname runtimeBeforeFork syscall.runtime_BeforeFork
func runtimeBeforeFork()

//go:linkname runtimeAfterFork syscall.runtime_AfterFork
func runtimeAfterFork()

//go:linkname runtimeAfterForkInChild syscall.runtime_AfterForkInChild
func runtimeAfterForkInChild()

// rawVfork is in vfork_amd64.s.
func rawVfork(trap, a1, a2, a3 uintptr) (r1 uintptr, err syscall.Errno)

// cloneArgs is the kernel's struct clone_args, as far as its cgroup.
type cloneArgs struct {
	flags      uint64
	pidFD      uint64
	childTID   uint64
	parentTID  uint64
	exitSignal uint64
	stack      uint64
	stackSize  uint64
	tls        uint64
	setTID     uint64
	setTIDSize uint64
	cgroup     uint64
}

// The steps of the child, which it reports a failure of.
const (
	stepSetsid = iota + 1
	stepJoin
	stepRoot
	stepUnshare
	stepMounts
	stepLimits
	stepBounding
	stepNoNewPrivs
	stepSeccomp
	stepGroups
	stepGID
	stepUID
	stepChdir
	stepFiles
	stepCtty
	stepExec
)

var stepNames = [...]string{
	stepSetsid:     "starting a session",
	stepJoin:       "entering the container's mount namespace",
	stepRoot:       "entering its root",
	stepUnshare:    "unsharing its namespaces",
	stepMounts:     "mounting its /proc",
	stepLimits:     "setting its resource limits",
	stepBounding:   "dropping capabilities from its bounding set",
	stepNoNewPrivs: "setting no_new_privs",
	stepSeccomp:    "installing its seccomp filter",
	stepGroups:     "setting its groups",
	stepGID:        "setting its group",
	stepUID:        "setting its user",
	stepChdir:      "entering its working directory",
	stepFiles:      "giving it its files",
	stepCtty:       "giving it its terminal",
}

// childMount is a mount the child makes, or with detach, a mount it takes
// away, or with move, a detached mount it moves onto target: mount(2)'s
// arguments, made before the fork, nil for an empty one; for a move, source
// is "" and fd the mount's.
type childMount struct {
	source, target, fstype, data *byte
	flags                        uintptr
	detach, move, optional       bool
	fd                           uintptr
}

// atFDCWD is AT_FDCWD as a system call's argument.
var atFDCWD = func() uintptr { n := unix.AT_FDCWD; return uintptr(n) }()

// childLimit is a resource limit the child sets.
type childLimit struct {
	resource uintptr
	limit    unix.Rlimit
}

// child is everything the child needs, made before the fork: after it,
// nothing may be allocated.
type child struct {
	argv0       *byte
	argv, envv  []*byte
	dir         *byte
	fds         []int
	nextfd      int
	clone       cloneArgs
	setsid      bool
	setctty     bool
	ctty        uintptr
	mntns       uintptr // a mount namespace the child joins first, or 0
	root        uintptr // a directory the child chroots to, or 0
	dot         *byte
	unshare     uintptr
	mounts      []childMount
	limits      []childLimit
	drop        []uintptr // capabilities to drop from the bounding set
	noNewPrivs  bool
	filter      *unix.SockFprog
	filterFlags uintptr
	// filterEarly installs the filter before the process takes its user,
	// while it may, as runc does without no_new_privs; with it, the filter
	// goes in last, so that it holds back nothing the child does.
	filterEarly bool
	cred        *syscall.Credential
}

// seccompFilter is a compiled seccomp filter, as seccomp(2) takes it.
type seccompFilter struct {
	insns []unix.SockFilter
	prog  unix.SockFprog
	flags uintptr
}

// forkExec starts exe held to c, as syscall.ForkExec would start it with
// attr. It understands what of attr init uses: Dir, Env, Files and, of Sys,
// Credential, Setsid, Setctty, Ctty, UseCgroupFD, CgroupFD, Cloneflags and
// Unshareflags. With c.root, exe and Dir are found below it.
func (c confinement) forkExec(exe string, args []string, attr *syscall.ProcAttr) (int, error) {
	ch, err := c.child(exe, args, attr)
	if err != nil {
		return 0, err
	}
	var pipe [2]int
	if err := syscall.Pipe2(pipe[:], syscall.O_CLOEXEC); err != nil {
		return 0, err
	}
	syscall.ForkLock.Lock()
	pid, err1 := forkAndExec(ch, pipe[1])
	syscall.ForkLock.Unlock()
	syscall.Close(pipe[1])
	defer syscall.Close(pipe[0])
	runtime.KeepAlive(ch)
	if err1 != 0 {
		return 0, fmt.Errorf("forking: %w", err1)
	}
	var b [8]byte
	n, rerr := readFull(pipe[0], b[:])
	if n == 0 && rerr == nil {
		return int(pid), nil // exec'd: the pipe closed
	}
	var ws syscall.WaitStatus
	for {
		if _, err := syscall.Wait4(int(pid), &ws, 0, nil); err != syscall.EINTR {
			break
		}
	}
	if n != len(b) {
		return 0, fmt.Errorf("starting the process: %d bytes of its failure, %v", n, rerr)
	}
	step := binary.LittleEndian.Uint32(b[:4])
	errno := syscall.Errno(binary.LittleEndian.Uint32(b[4:]))
	if step == stepExec || int(step) >= len(stepNames) {
		return 0, errno
	}
	return 0, fmt.Errorf("%s: %w", stepNames[step], errno)
}

func readFull(fd int, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := syscall.Read(fd, b[n:])
		switch {
		case err == syscall.EINTR:
			continue
		case err != nil:
			return n, err
		case m == 0:
			return n, nil
		}
		n += m
	}
	return n, nil
}

// child makes the child's arguments.
func (c confinement) child(exe string, args []string, attr *syscall.ProcAttr) (*child, error) {
	ch := &child{}
	var err error
	if ch.argv0, err = syscall.BytePtrFromString(exe); err != nil {
		return nil, err
	}
	if ch.argv, err = syscall.SlicePtrFromStrings(args); err != nil {
		return nil, err
	}
	if ch.envv, err = syscall.SlicePtrFromStrings(attr.Env); err != nil {
		return nil, err
	}
	if attr.Dir != "" {
		if ch.dir, err = syscall.BytePtrFromString(attr.Dir); err != nil {
			return nil, err
		}
	}
	ch.fds = make([]int, len(attr.Files))
	ch.nextfd = len(attr.Files)
	for i, f := range attr.Files {
		ch.fds[i] = int(f)
		if ch.nextfd < int(f) {
			ch.nextfd = int(f)
		}
	}
	ch.nextfd++
	ch.clone = cloneArgs{flags: unix.CLONE_VM | unix.CLONE_VFORK, exitSignal: uint64(syscall.SIGCHLD)}
	if sys := attr.Sys; sys != nil {
		if sys.UseCgroupFD {
			ch.clone.flags |= unix.CLONE_INTO_CGROUP
			ch.clone.cgroup = uint64(sys.CgroupFD)
		}
		ch.clone.flags |= uint64(sys.Cloneflags)
		ch.setsid, ch.setctty, ch.ctty = sys.Setsid, sys.Setctty, uintptr(sys.Ctty)
		ch.unshare = sys.Unshareflags
		ch.cred = sys.Credential
	}
	if c.root > 0 {
		ch.root = uintptr(c.root)
		if ch.dot, err = syscall.BytePtrFromString("."); err != nil {
			return nil, err
		}
	}
	if c.mntns > 0 {
		ch.mntns = uintptr(c.mntns)
	}
	for _, m := range c.mounts {
		var cm childMount
		for _, f := range []struct {
			p **byte
			s string
		}{{&cm.source, m.source}, {&cm.target, m.target}, {&cm.fstype, m.fstype}, {&cm.data, m.data}} {
			if f.s == "" {
				continue
			}
			if *f.p, err = syscall.BytePtrFromString(f.s); err != nil {
				return nil, err
			}
		}
		cm.flags, cm.detach, cm.optional = m.flags, m.detach, m.optional
		if m.move {
			cm.move, cm.fd = true, uintptr(m.fd)
			if cm.source, err = syscall.BytePtrFromString(""); err != nil {
				return nil, err
			}
		}
		ch.mounts = append(ch.mounts, cm)
	}
	// What init's children have, unless the container says otherwise.
	ch.limits = append(ch.limits, childLimit{unix.RLIMIT_NOFILE, openFiles})
	for _, l := range c.rlimits {
		ch.limits = append(ch.limits, childLimit{uintptr(l.Type), unix.Rlimit{Cur: l.Soft, Max: l.Hard}})
	}
	if c.caps != nil {
		for n := range 64 {
			if *c.caps>>n&1 == 0 {
				ch.drop = append(ch.drop, uintptr(n))
			}
		}
	}
	ch.noNewPrivs = c.noNewPrivileges
	if c.filter != nil {
		ch.filter = &c.filter.prog
		ch.filterFlags = c.filter.flags
		ch.filterEarly = !c.noNewPrivileges
	}
	return ch, nil
}

// forkAndExec forks, and execs ch in the child. The parent gets the child's
// pid; the child writes the step it failed at and its errno to pipe.
func forkAndExec(ch *child, pipe int) (uintptr, syscall.Errno) {
	pid, err := forkAndExecInChild(ch, pipe)
	runtimeAfterFork()
	return pid, err
}

// forkAndExecInChild is syscall's forkAndExecInChild1 for a child: once
// forked, it allocates nothing and calls nothing but system calls, as it
// runs on its parent's stack until it execs.
//
//go:noinline
//go:norace
//go:nocheckptr
func forkAndExecInChild(ch *child, pipe int) (pid uintptr, err1 syscall.Errno) {
	var (
		step   uint32
		i      int
		fd     []int
		nextfd int
		groups uintptr
		msg    [2]uint32
	)
	fd = ch.fds
	nextfd = ch.nextfd

	runtimeBeforeFork()
	pid, err1 = rawVfork(unix.SYS_CLONE3, uintptr(unsafe.Pointer(&ch.clone)), unsafe.Sizeof(ch.clone), 0)
	if err1 == syscall.ENOSYS && ch.clone.flags&unix.CLONE_INTO_CGROUP == 0 {
		// clone3 refused, as a seccomp filter may refuse it, init's
		// own when it runs in a container: clone does as well.
		pid, err1 = rawVfork(syscall.SYS_CLONE, uintptr(ch.clone.flags)|uintptr(syscall.SIGCHLD), 0, 0)
	}
	if err1 != 0 || pid != 0 {
		return // the parent, at once, as the child is on this stack
	}

	// The child.
	if ch.setsid {
		step = stepSetsid
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_SETSID, 0, 0, 0); err1 != 0 {
			goto childerror
		}
	}
	runtimeAfterForkInChild()
	if ch.mntns != 0 {
		// An exec's: the container's mount namespace, whose root, the
		// container's, becomes its root and working directory. Its own fs
		// is not its parent's, so it may.
		step = stepJoin
		if _, _, err1 = syscall.RawSyscall(unix.SYS_SETNS, ch.mntns, unix.CLONE_NEWNS, 0); err1 != 0 {
			goto childerror
		}
	}
	if ch.root != 0 {
		// Before it unshares the mount namespace: the new one's root is
		// then the one it chose.
		step = stepRoot
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_FCHDIR, ch.root, 0, 0); err1 != 0 {
			goto childerror
		}
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_CHROOT, uintptr(unsafe.Pointer(ch.dot)), 0, 0); err1 != 0 {
			goto childerror
		}
	}
	if ch.unshare != 0 {
		step = stepUnshare
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_UNSHARE, ch.unshare, 0, 0); err1 != 0 {
			goto childerror
		}
	}
	step = stepMounts
	for i = 0; i < len(ch.mounts); i++ {
		switch {
		case ch.mounts[i].detach:
			_, _, err1 = syscall.RawSyscall(syscall.SYS_UMOUNT2, uintptr(unsafe.Pointer(ch.mounts[i].target)), unix.MNT_DETACH, 0)
			if err1 == syscall.EINVAL {
				err1 = 0 // nothing mounted there
			}
		case ch.mounts[i].move:
			_, _, err1 = syscall.RawSyscall6(unix.SYS_MOVE_MOUNT, ch.mounts[i].fd, uintptr(unsafe.Pointer(ch.mounts[i].source)),
				atFDCWD, uintptr(unsafe.Pointer(ch.mounts[i].target)), unix.MOVE_MOUNT_F_EMPTY_PATH, 0)
		default:
			_, _, err1 = syscall.RawSyscall6(syscall.SYS_MOUNT, uintptr(unsafe.Pointer(ch.mounts[i].source)),
				uintptr(unsafe.Pointer(ch.mounts[i].target)), uintptr(unsafe.Pointer(ch.mounts[i].fstype)),
				ch.mounts[i].flags, uintptr(unsafe.Pointer(ch.mounts[i].data)), 0)
		}
		if err1 != 0 && ch.mounts[i].optional {
			err1 = 0
		}
		if err1 != 0 {
			goto childerror
		}
	}
	step = stepLimits
	for i = 0; i < len(ch.limits); i++ {
		if _, _, err1 = syscall.RawSyscall6(syscall.SYS_PRLIMIT64, 0, ch.limits[i].resource,
			uintptr(unsafe.Pointer(&ch.limits[i].limit)), 0, 0, 0); err1 != 0 {
			goto childerror
		}
	}
	step = stepBounding
	for i = 0; i < len(ch.drop); i++ {
		_, _, err1 = syscall.RawSyscall6(syscall.SYS_PRCTL, unix.PR_CAPBSET_DROP, ch.drop[i], 0, 0, 0, 0)
		if err1 == syscall.EINVAL {
			err1 = 0
			break // past the kernel's last
		}
		if err1 != 0 {
			goto childerror
		}
	}
	if ch.filter != nil && ch.filterEarly {
		step = stepSeccomp
		if _, _, err1 = syscall.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, ch.filterFlags,
			uintptr(unsafe.Pointer(ch.filter))); err1 != 0 {
			goto childerror
		}
	}
	if ch.cred != nil {
		groups = 0
		if len(ch.cred.Groups) > 0 {
			groups = uintptr(unsafe.Pointer(&ch.cred.Groups[0]))
		}
		step = stepGroups
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_SETGROUPS, uintptr(len(ch.cred.Groups)), groups, 0); err1 != 0 {
			goto childerror
		}
		step = stepGID
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_SETGID, uintptr(ch.cred.Gid), 0, 0); err1 != 0 {
			goto childerror
		}
		step = stepUID
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_SETUID, uintptr(ch.cred.Uid), 0, 0); err1 != 0 {
			goto childerror
		}
	}
	if ch.dir != nil {
		step = stepChdir
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_CHDIR, uintptr(unsafe.Pointer(ch.dir)), 0, 0); err1 != 0 {
			goto childerror
		}
	}

	// The files, as Go's child gives them. First, those that pass 2 would
	// overwrite go above all of them.
	step = stepFiles
	if pipe < nextfd {
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_DUP3, uintptr(pipe), uintptr(nextfd), syscall.O_CLOEXEC); err1 != 0 {
			goto childerror
		}
		pipe = nextfd
		nextfd++
	}
	for i = 0; i < len(fd); i++ {
		if fd[i] >= 0 && fd[i] < i {
			if nextfd == pipe {
				nextfd++
			}
			if _, _, err1 = syscall.RawSyscall(syscall.SYS_DUP3, uintptr(fd[i]), uintptr(nextfd), syscall.O_CLOEXEC); err1 != 0 {
				goto childerror
			}
			fd[i] = nextfd
			nextfd++
		}
	}
	// Then each in its place, not closed on exec.
	for i = 0; i < len(fd); i++ {
		if fd[i] == -1 {
			syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(i), 0, 0)
			continue
		}
		if fd[i] == i {
			if _, _, err1 = syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd[i]), syscall.F_SETFD, 0); err1 != 0 {
				goto childerror
			}
			continue
		}
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_DUP3, uintptr(fd[i]), uintptr(i), 0); err1 != 0 {
			goto childerror
		}
	}
	for i = len(fd); i < 3; i++ {
		syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(i), 0, 0)
	}
	if ch.setctty {
		step = stepCtty
		if _, _, err1 = syscall.RawSyscall(syscall.SYS_IOCTL, ch.ctty, syscall.TIOCSCTTY, 1); err1 != 0 {
			goto childerror
		}
	}
	if ch.noNewPrivs {
		step = stepNoNewPrivs
		if _, _, err1 = syscall.RawSyscall6(syscall.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0); err1 != 0 {
			goto childerror
		}
	}
	if ch.filter != nil && !ch.filterEarly {
		step = stepSeccomp
		if _, _, err1 = syscall.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, ch.filterFlags,
			uintptr(unsafe.Pointer(ch.filter))); err1 != 0 {
			goto childerror
		}
	}
	step = stepExec
	_, _, err1 = syscall.RawSyscall(syscall.SYS_EXECVE, uintptr(unsafe.Pointer(ch.argv0)),
		uintptr(unsafe.Pointer(&ch.argv[0])), uintptr(unsafe.Pointer(&ch.envv[0])))

childerror:
	msg[0], msg[1] = step, uint32(err1)
	syscall.RawSyscall(syscall.SYS_WRITE, uintptr(pipe), uintptr(unsafe.Pointer(&msg[0])), unsafe.Sizeof(msg))
	for {
		syscall.RawSyscall(syscall.SYS_EXIT, 253, 0, 0)
	}
}
