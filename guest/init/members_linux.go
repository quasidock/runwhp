//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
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
	pci   []string // its devices
	// Under the set's lock: the member init's pid and init's end of its
	// link, once forked; whether it was asked to end before; its memory in
	// a guest that grows.
	pid      int
	link     *os.File
	endAsked bool
	memory   uint64
	endOnce  sync.Once
	// ended is closed once the member init is reaped, its devices let go
	// of, and the host told.
	ended chan struct{}
}

// memberSet are the members this init runs, by index.
type memberSet struct {
	mu      sync.Mutex
	byIndex map[int]*member
	// closed is set as the container ends: no member starts after.
	closed bool
	// n is how many there are, read without the lock by those that need
	// do nothing without members.
	n atomic.Int32
}

// add records m, unless one with its index runs or the set is closed.
func (s *memberSet) add(m *member) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return errors.New("the container is ending")
	case s.byIndex[m.index] != nil:
		return fmt.Errorf("member %d runs already", m.index)
	}
	s.byIndex[m.index] = m
	s.n.Add(1)
	return nil
}

// remove forgets m.
func (s *memberSet) remove(m *member) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byIndex[m.index] == m {
		delete(s.byIndex, m.index)
		s.n.Add(-1)
	}
}

// started records m's member init, and reports whether m was asked to end
// before it was forked.
func (s *memberSet) started(m *member, pid int, link *os.File) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.pid, m.link = pid, link
	return m.endAsked
}

// endAsked records that m is asked to end, and returns its member init's
// pid and link: 0 and nil if it is not forked yet.
func (s *memberSet) endAsked(m *member) (int, *os.File) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.endAsked = true
	return m.pid, m.link
}

// get returns member k, or nil.
func (s *memberSet) get(k int) *member {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byIndex[k]
}

// memory is the sum of the members' memory.
func (s *memberSet) memory() uint64 {
	if s.n.Load() == 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum uint64
	for _, m := range s.byIndex {
		sum += m.memory
	}
	return sum
}

// setMemory sets member k's memory, and reports whether it runs.
func (s *memberSet) setMemory(k int, memory uint64) bool {
	s.mu.Lock()
	m := s.byIndex[k]
	if m != nil {
		m.memory = memory
	}
	s.mu.Unlock()
	if m != nil {
		wakeGrowth()
	}
	return m != nil
}

// close keeps any member from starting, and returns those running.
func (s *memberSet) close() []*member {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	all := make([]*member, 0, len(s.byIndex))
	for _, m := range s.byIndex {
		all = append(all, m)
	}
	return all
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
