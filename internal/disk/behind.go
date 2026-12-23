package disk

import (
	"sync"
	"sync/atomic"
	"time"
)

// Behind is a disk that flushes itself, for a guest that never asks it to:
// FreeBSD's UFS writes what a program syncs, and takes a write that ended
// for one that lasts. What is written reaches the host's disk within about
// the time given, rather than whenever Windows gets to it. That is all it
// is for: whatever happens to runwhp, Windows still has the writes.
type Behind struct {
	Backing
	after  time.Duration
	failed func(error)

	dirty atomic.Bool // there are writes, and a flush to come for them
	flush sync.Mutex  // held for a flush

	mu    sync.Mutex // guards the rest: a write never waits for a flush
	timer *time.Timer
	ended bool
}

// NewBehind returns d flushing itself that long after a write. failed takes
// what goes wrong with a flush, which is then tried again.
func NewBehind(d Backing, after time.Duration, failed func(error)) *Behind {
	return &Behind{Backing: d, after: after, failed: failed}
}

// WriteAt writes to the disk.
func (b *Behind) WriteAt(p []byte, off int64) (int, error) {
	n, err := b.Backing.WriteAt(p, off)
	if !b.dirty.Load() && !b.dirty.Swap(true) {
		b.later()
	}
	return n, err
}

func (b *Behind) later() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ended {
		b.timer = time.AfterFunc(b.after, func() {
			if err := b.Sync(); err != nil {
				b.failed(err)
			}
		})
	}
}

// Sync flushes what was written before it.
func (b *Behind) Sync() error {
	b.flush.Lock()
	defer b.flush.Unlock()
	// A write that ends from here on arms the next flush.
	b.dirty.Store(false)
	err := b.Backing.Sync()
	if err != nil && !b.dirty.Swap(true) {
		b.later()
	}
	return err
}

// Close flushes what is left, and ends the flushes. The disk stays open.
func (b *Behind) Close() error {
	b.mu.Lock()
	b.ended = true
	if b.timer != nil {
		b.timer.Stop()
	}
	b.mu.Unlock()
	if !b.dirty.Load() {
		b.flush.Lock() // one under way
		b.flush.Unlock()
		return nil
	}
	return b.Sync()
}
