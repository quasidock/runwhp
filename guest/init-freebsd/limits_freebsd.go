package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// startProcess starts exe in a jail, as attr says, with --ulimit's limits
// on it.
func startProcess(exe string, args []string, attr *syscall.ProcAttr, limits []guestspec.Rlimit) (int, error) {
	if len(limits) == 0 {
		return syscall.ForkExec(exe, args, attr)
	}
	return startLimited(exe, args, attr, limits)
}

// A process's limits can only be set by itself, before it is the
// container's: the limit helper sets them, enters the jail, gives up root and
// runs the process in its own place.
const limitHelperArg = "limit-helper"

type limitHelperSpec struct {
	Exe        string
	Args       []string
	Dir        string
	Jail       int
	Credential *syscall.Credential
	Limits     []guestspec.Rlimit
}

func startLimited(exe string, args []string, attr *syscall.ProcAttr, limits []guestspec.Rlimit) (int, error) {
	spec, err := json.Marshal(limitHelperSpec{Exe: exe, Args: args, Dir: attr.Dir, Jail: attr.Sys.Jail, Credential: attr.Sys.Credential, Limits: limits})
	if err != nil {
		return 0, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	helper, sys := *attr, *attr.Sys
	sys.Jail, sys.Credential = 0, nil
	helper.Dir, helper.Sys = "/", &sys
	helper.Files = append(append([]uintptr(nil), attr.Files...), w.Fd())
	pid, err := syscall.ForkExec("/init", []string{"init", limitHelperArg, string(spec)}, &helper)
	w.Close()
	if err != nil {
		return 0, err
	}
	// The pipe ends as the process takes the helper's place, or says why it
	// could not. The helper then exits, which its reaper sees: the caller
	// takes the error for a process that never was.
	var e [4]byte
	if _, err := io.ReadFull(r, e[:]); err == nil {
		return 0, syscall.Errno(binary.LittleEndian.Uint32(e[:]))
	}
	return pid, nil
}

func limitHelper() {
	const report = 3
	fail := func(err error) {
		e, ok := err.(syscall.Errno)
		if !ok {
			e = syscall.EINVAL
		}
		syscall.Write(report, binary.LittleEndian.AppendUint32(nil, uint32(e)))
		os.Exit(127)
	}
	syscall.CloseOnExec(report)
	var s limitHelperSpec
	if err := json.Unmarshal([]byte(os.Args[2]), &s); err != nil {
		fail(err)
	}
	if _, _, e := syscall.Syscall(unix.SYS_JAIL_ATTACH, uintptr(s.Jail), 0, 0); e != 0 {
		fail(e)
	}
	if c := s.Credential; c != nil {
		groups := make([]int, len(c.Groups))
		for i, g := range c.Groups {
			groups[i] = int(g)
		}
		if err := syscall.Setgroups(groups); err != nil {
			fail(err)
		}
		if err := syscall.Setgid(int(c.Gid)); err != nil {
			fail(err)
		}
	}
	if err := syscall.Chdir(s.Dir); err != nil {
		fail(err)
	}
	for _, l := range s.Limits {
		which, ok := guestspec.FreeBSDRlimit(l.Type)
		if !ok {
			continue // the host refuses them
		}
		// FreeBSD's limits are signed: the largest is no limit.
		lim := syscall.Rlimit{Cur: int64(min(l.Soft, math.MaxInt64)), Max: int64(min(l.Hard, math.MaxInt64))}
		if err := syscall.Setrlimit(which, &lim); err != nil {
			fail(err)
		}
	}
	if c := s.Credential; c != nil {
		if err := syscall.Setuid(int(c.Uid)); err != nil {
			fail(err)
		}
	}
	fail(syscall.Exec(s.Exe, s.Args, os.Environ()))
}

// setLimits holds the container's processes to l: to as many of the guest's
// processors as it leaves them, as FreeBSD has no CPU quota runwhp can use.
func setLimits(jid int, l guestspec.Limits) error {
	n := len(hostCPUs())
	if l.NanoCPUs > 0 {
		n = min(n, int((l.NanoCPUs+1e9-1)/1e9))
	}
	if l.CPUs != "" { // the first few, "0" or "0-3"
		_, last, ok := strings.Cut(l.CPUs, "-")
		if !ok {
			last = l.CPUs
		}
		if k, err := strconv.Atoi(last); err == nil {
			n = min(n, k+1)
		}
	}
	const levelWhich, whichJail = 3, 5
	var mask [cpuSetWords]uint64
	for _, c := range hostCPUs()[:max(n, 1)] {
		mask[c/64] |= 1 << (c % 64)
	}
	if _, _, e := unix.Syscall6(unix.SYS_CPUSET_SETAFFINITY, levelWhich, whichJail, uintptr(jid), unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask)), 0); e != 0 {
		return fmt.Errorf("the container's processors: %w", e)
	}
	return nil
}

// cpuSetWords is the size of a cpuset_t, for as many processors as any
// kernel takes.
const cpuSetWords = 1024 / 64

// hostCPUs are the processors init itself may use, all of the guest's.
func hostCPUs() []int {
	const levelWhich, whichPID = 3, 2
	var mask [cpuSetWords]uint64
	self := ^uintptr(0) // -1
	if _, _, e := unix.Syscall6(unix.SYS_CPUSET_GETAFFINITY, levelWhich, whichPID, self, unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask)), 0); e != 0 {
		return []int{0}
	}
	var out []int
	for i, w := range mask {
		for ; w != 0; w &= w - 1 {
			out = append(out, i*64+bits.TrailingZeros64(w))
		}
	}
	return out
}
