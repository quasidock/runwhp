//go:build windows

package hostfs

import (
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// Closing a file the guest released waits for Windows, about 0.1 ms on
// NTFS for a file just written, and more with what is pending of it to
// write first. The guest does not wait for a release, but the vCPU that
// sent it would: so a release is answered at once, and its handle closed
// by a closer.
//
// What could tell a handle is still open waits for the closers: Windows
// refuses to rename a directory with a file under it open, so a directory
// rename waits for every close in flight, as does the file system's end.
// A file's later opens and changes need no wait: its handle shares
// everything, and what is pending of it is written first (see settle).
// An unlink is closed at once, as its name goes only then.

// closers is how many goroutines close released handles.
const closers = 4

type closer struct {
	once  sync.Once
	jobs  chan *handle
	mu    sync.Mutex
	idle  sync.Cond
	count int // handles queued or closing
}

// closeLater has h, which the guest released, closed by a closer, or
// closes it now if the closers are behind.
func (fs *FS) closeLater(h *handle) {
	c := &fs.closer
	c.once.Do(func() {
		c.jobs = make(chan *handle, 256)
		c.idle.L = &c.mu
		for range closers {
			go func() {
				for h := range c.jobs {
					fs.finish(h)
					c.mu.Lock()
					if c.count--; c.count == 0 {
						c.idle.Broadcast()
					}
					c.mu.Unlock()
				}
			}()
		}
	})
	c.mu.Lock()
	c.count++
	c.mu.Unlock()
	select {
	case c.jobs <- h:
	default:
		fs.finish(h)
		c.mu.Lock()
		if c.count--; c.count == 0 {
			c.idle.Broadcast()
		}
		c.mu.Unlock()
	}
}

// closeDelay, set by tests, slows each close down, so that a test finds
// closes in flight.
var closeDelay time.Duration

// finish writes what is pending of h's file and closes h.
func (fs *FS) finish(h *handle) {
	if closeDelay > 0 {
		time.Sleep(closeDelay)
	}
	if h.write {
		fs.settle(h.key)
		// Windows may note the last write's time as the file is closed.
		defer fs.mineFile(h.key, h.path)()
	}
	h.mu.Lock()
	h.closed = true
	if err := closeHandle(h.h); err != nil {
		fs.logf("closing a released file: %v", err)
	}
	h.mu.Unlock()
}

// closing says whether a released handle is still open.
func (fs *FS) closing() bool {
	c := &fs.closer
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count > 0
}

// drainCloses waits until no released handle is left open.
func (fs *FS) drainCloses() {
	c := &fs.closer
	c.mu.Lock()
	for c.count > 0 {
		if c.idle.L == nil {
			break
		}
		c.idle.Wait()
	}
	c.mu.Unlock()
}

// use calls f with h's Windows handle, unless a closer has closed it.
func (h *handle) use(f func(windows.Handle) error) (ok bool, err error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return false, nil
	}
	return true, f(h.h)
}
