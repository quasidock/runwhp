package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// kinfo is a struct kinfo_proc, of kern.proc.proc: a process.
type kinfo []byte

// Where it has what init reads of it: see sys/user.h, from which a compiler
// gave them. Its size comes first.
const (
	kinfoPID     = 72
	kinfoPPID    = 76
	kinfoPGID    = 80
	kinfoTPGID   = 84
	kinfoSID     = 88
	kinfoUID     = 168
	kinfoSize    = 256 // of its memory, in bytes
	kinfoRSS     = 264 // in pages
	kinfoRuntime = 328 // in microseconds
	kinfoStart   = 336 // a struct timeval
	kinfoStat    = 388
	kinfoNice    = 389
	kinfoComm    = 447
	kinfoTTY     = 560
	kinfoJail    = 592
	kinfoThreads = 596
)

// States of a process, in kinfoStat.
const (
	procRunning  = 2
	procSleeping = 3
	procStopped  = 4
	procZombie   = 5
)

func (k kinfo) int32(at int) int     { return int(int32(binary.LittleEndian.Uint32(k[at:]))) }
func (k kinfo) uint64(at int) uint64 { return binary.LittleEndian.Uint64(k[at:]) }
func (k kinfo) pid() int             { return k.int32(kinfoPID) }

// jailed lists the processes in jail jid.
func jailed(jid int) []kinfo {
	b, err := unix.SysctlRaw("kern.proc.proc")
	if err != nil {
		return nil
	}
	var out []kinfo
	for len(b) >= 4 {
		size := int(binary.LittleEndian.Uint32(b))
		if size < kinfoThreads+4 || size > len(b) {
			break
		}
		if k := kinfo(b[:size]); k.int32(kinfoJail) == jid {
			out = append(out, k)
		}
		b = b[size:]
	}
	return out
}

// threadsIn counts the threads of the processes in jail jid.
func threadsIn(jid int) int {
	n := 0
	for _, k := range jailed(jid) {
		n += k.int32(kinfoThreads)
	}
	return n
}

// sendTop answers a request for the container's processes.
func (c *controller) sendTop(seq uint64) {
	top := &guestspec.Processes{Seq: seq, Now: time.Now()}
	pages, _ := unix.SysctlUint32("vm.stats.vm.v_page_count")
	top.MemTotal = uint64(pages) * uint64(os.Getpagesize())
	data, _ := os.ReadFile(filepath.Join(root, "etc/passwd"))
	users, ttys := passwd.Names(data), terminalNumbers()
	for _, k := range jailed(c.jailID()) {
		top.Procs = append(top.Procs, process(k, users, ttys))
	}
	c.send(guestspec.Event{Top: top})
}

// process is k as Linux's /proc would have it.
func process(k kinfo, users map[uint32]string, ttys map[uint64]uint32) guestspec.Process {
	comm, _, _ := bytes.Cut(k[kinfoComm:kinfoComm+20], []byte{0})
	p := guestspec.Process{
		PID: k.pid(), PPID: k.int32(kinfoPPID), PGID: k.int32(kinfoPGID), SID: k.int32(kinfoSID), TPGID: k.int32(kinfoTPGID),
		UID: uint32(k.int32(kinfoUID)), Nice: int(int8(k[kinfoNice])), Threads: k.int32(kinfoThreads), TTY: ttys[k.uint64(kinfoTTY)],
		Start: time.Unix(int64(k.uint64(kinfoStart)), int64(k.uint64(kinfoStart+8))*1000), CPU: time.Duration(k.uint64(kinfoRuntime)) * time.Microsecond,
		VSZ: k.uint64(kinfoSize), RSS: k.uint64(kinfoRSS) * uint64(os.Getpagesize()), Comm: string(comm),
	}
	p.User = users[p.UID]
	switch k[kinfoStat] {
	case procRunning:
		p.State = "R"
	case procSleeping:
		p.State = "S"
	case procStopped:
		p.State = "T"
	case procZombie:
		p.State = "Z"
	default:
		p.State = "D"
	}
	if args, err := unix.SysctlRaw("kern.proc.args", p.PID); err == nil {
		if args = bytes.TrimRight(args, "\x00"); len(args) > 0 {
			p.Args = strings.Split(string(args), "\x00")
		}
	}
	return p
}

// terminalNumbers maps the devices of the guest's pseudo-terminals to the
// numbers Linux gives them, by which the host names them.
func terminalNumbers() map[uint64]uint32 {
	out := map[uint64]uint32{}
	paths, _ := filepath.Glob("/dev/pts/[0-9]*")
	for _, p := range paths {
		n, err := strconv.Atoi(filepath.Base(p))
		var st unix.Stat_t
		if err == nil && n < 8*256 && unix.Stat(p, &st) == nil {
			out[st.Rdev] = uint32(136+n/256)<<8 | uint32(n%256)
		}
	}
	return out
}

// freezeWait bounds how long the container's processes get to stop: one
// waiting for its disk stops once it has it.
const freezeWait = 10 * time.Second

// freeze stops the container's processes, or has them go on. FreeBSD has
// nothing like Linux's freezer: they are stopped by SIGSTOP, which a process
// can see of its children.
func (c *controller) freeze(frozen bool) error {
	c.freezeMu.Lock()
	defer c.freezeMu.Unlock()
	jid := c.jailID()
	if !frozen {
		c.thaw(jid)
		return nil
	}
	c.stopped = map[int]bool{}
	was := map[int]bool{} // stopped already, by the container
	for _, k := range jailed(jid) {
		was[k.pid()] = k[kinfoStat] == procStopped
	}
	for deadline := time.Now().Add(freezeWait); ; time.Sleep(time.Millisecond) {
		running := 0
		for _, k := range jailed(jid) {
			if pid := k.pid(); k[kinfoStat] != procStopped && k[kinfoStat] != procZombie {
				running++
				if !was[pid] && syscall.Kill(pid, syscall.SIGSTOP) == nil {
					c.stopped[pid] = true
				}
			}
		}
		if running == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			c.thaw(jid)
			return fmt.Errorf("%d of the container's processes did not stop within %v", running, freezeWait)
		}
	}
}

// thaw has the processes freeze stopped go on, children before their
// parents, which so find none stopped.
func (c *controller) thaw(jid int) {
	parents := map[int]int{}
	var pids []int
	for _, k := range jailed(jid) {
		parents[k.pid()] = k.int32(kinfoPPID)
		if c.stopped[k.pid()] {
			pids = append(pids, k.pid())
		}
	}
	depth := func(pid int) (n int) {
		for ; parents[pid] != 0 && n < len(parents); pid = parents[pid] {
			n++
		}
		return n
	}
	slices.SortFunc(pids, func(a, b int) int { return depth(b) - depth(a) })
	for _, pid := range pids {
		syscall.Kill(pid, syscall.SIGCONT)
	}
	c.stopped = nil
}
