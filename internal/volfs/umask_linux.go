//go:build linux

package volfs

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
)

// A guest's kernel applies its processes' umasks before it asks for a
// file to be made, so the server must make it with the mode asked, which
// a umask of its own would cut down. A guest serving nothing else sets its
// process's umask to 0. A container's guest serving a volume its container
// has to itself cannot: the container's processes, which init starts,
// would get it. KeepUmask has the volume make files on threads of its own
// instead, each with a umask of 0 in a file system context of its own,
// which nothing else shares. A mode the process's umask takes nothing from,
// as most are, the guest's process having had the same one, needs no such
// thread, nor the hand-off to it.

type creation struct {
	c    fuse.Context
	f    func() error
	done chan error
}

// KeepUmask has v make files on threads umask 0 is set on alone, leaving
// the process's umask as it is. It must be called before any session
// starts.
func (v *Volume) KeepUmask(threads int) error {
	umask, err := processUmask()
	if err != nil {
		return err
	}
	reqs := make(chan creation)
	ready := make(chan error, threads)
	for range threads {
		go creator(reqs, ready)
	}
	for range threads {
		if err := <-ready; err != nil {
			close(reqs)
			return err
		}
	}
	v.creators, v.umask = reqs, umask
	return nil
}

// processUmask is the process's umask, which umask(2) tells only by
// changing it. It asks for its own thread's, which no creator runs on:
// /proc/self is the first thread, which may be a creator of another
// volume's, whose umask is 0.
func processUmask() (uint32, error) {
	b, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "Umask:"); ok {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 8, 32)
			return uint32(n), err
		}
	}
	return 0, errors.New("/proc/self/status gives no umask")
}

// creator makes files for v on a thread of its own, which it never lets
// go: its file system context, umask, root and working directory, is no
// longer the process's, and the thread ends with the goroutine. The Go
// runtime starts new threads from its template thread, not from a locked
// one, so none inherits that context.
func creator(reqs <-chan creation, ready chan<- error) {
	runtime.LockOSThread()
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		ready <- fmt.Errorf("a thread of its own to make files on: %w", err)
		return
	}
	unix.Umask(0)
	ready <- nil
	for cr := range reqs {
		cr.done <- as(cr.c, cr.f)
	}
}

// create makes a file with mode, as c, with f: on a thread of KeepUmask's,
// if it was called and the process's umask would change the mode.
func (v *Volume) create(c fuse.Context, mode uint32, f func() error) error {
	if v.creators == nil || mode&v.umask == 0 {
		return as(c, f)
	}
	done := make(chan error, 1)
	v.creators <- creation{c, f, done}
	return <-done
}
