//go:build linux

package main

import (
	"bytes"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
)

// A guest's init starts a member init for each member the host asks for: a
// container that shares the guest's network, as --network container:NAME
// asks. Its processes are in the guest's PID namespace too, as init's
// children, but they are not the container's: listing, counting and
// signalling the container's processes passes them over.

// member is a member init this init started.
type member struct {
	index int
	pid   int
}

// memberSet are the members this init runs, by index.
type memberSet struct {
	mu      sync.Mutex
	byIndex map[int]*member
	// n is how many there are, read without the lock by those that need
	// do nothing without members.
	n atomic.Int32
}

var members = &memberSet{byIndex: map[int]*member{}}

// initPids returns the member inits' pids, or nil without members.
func (s *memberSet) initPids() map[int]bool {
	if s.n.Load() == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pids := make(map[int]bool, len(s.byIndex))
	for _, m := range s.byIndex {
		pids[m.pid] = true
	}
	return pids
}

// asMember is set in a member init: its /proc is its PID namespace's, in
// which it is pid 1 and the kernel's threads are not.
var asMember bool

// procFilter tells the container's processes from the rest of a /proc's.
type procFilter struct {
	member bool
	// inits are the member inits' pids; with any, the members' processes
	// are told by their cgroups.
	inits map[int]bool
}

func newProcFilter() procFilter {
	return procFilter{member: asMember, inits: members.initPids()}
}

// skipPid reports whether pid is not the container's by its number alone:
// init's, the kernel's thread daemon's, or a member init's.
func (f procFilter) skipPid(pid int) bool {
	if f.member {
		return pid <= 1
	}
	return pid <= 2 || f.inits[pid]
}

// skipParent reports whether a process whose parent is ppid is not the
// container's: one of the kernel's threads.
func (f procFilter) skipParent(ppid int) bool {
	return !f.member && ppid == 2
}

// skipCgroup reports whether the process whose /proc/PID/cgroup is cgroup
// is a member's.
func (f procFilter) skipCgroup(cgroup func() ([]byte, error)) bool {
	if len(f.inits) == 0 {
		return false
	}
	data, err := cgroup()
	return err == nil && isMemberCgroup(data)
}

// containerPids lists the container's processes, as tasks counts them.
func (m *memFiles) containerPids() []int {
	if m.proc == nil {
		return nil
	}
	m.procMu.Lock()
	defer m.procMu.Unlock()
	if _, err := m.proc.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	names, err := m.proc.Readdirnames(-1)
	if err != nil {
		return nil
	}
	dir := int(m.proc.Fd())
	filter := newProcFilter()
	var pids []int
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil || filter.skipPid(pid) {
			continue
		}
		stat, err := readAt(dir, name+"/stat")
		if err != nil {
			continue
		}
		ppid, _, ok := parseStat(stat)
		if !ok || filter.skipParent(ppid) || filter.skipCgroup(func() ([]byte, error) { return readAt(dir, name+"/cgroup") }) {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}

// memberCgroupPrefix starts the cgroup of each member's processes, as a
// process's /proc/PID/cgroup names it in init's cgroup namespace.
var memberCgroupPrefix = []byte("0::/pod/m")

// isMemberCgroup reports whether a /proc/PID/cgroup names a member's
// cgroup, or one below it.
func isMemberCgroup(data []byte) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		rest, ok := bytes.CutPrefix(line, memberCgroupPrefix)
		if !ok {
			continue
		}
		digits := rest
		if i := bytes.IndexByte(rest, '/'); i >= 0 {
			digits = rest[:i]
		}
		if _, err := strconv.Atoi(string(digits)); err == nil && len(digits) > 0 {
			return true
		}
	}
	return false
}
