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
//
// What the guest frees it gives back to the host after such a flush, and
// not before: until then the disk may still say, should Windows stop, that
// a file has what was freed.
type Behind struct {
	Backing
	after  time.Duration
	failed func(error)
	// scratch says nothing has to last: there are no flushes, and what is
	// freed is given back just as late.
	scratch bool

	dirty atomic.Bool // there are writes, and a flush to come for them
	flush sync.Mutex  // held for a flush

	mu    sync.Mutex // guards the rest: a write never waits for a flush
	timer *time.Timer
	ended bool

	// gate is held for reading by writes, and for writing as space is given
	// back: what is freed may be written to again at once.
	gate  sync.RWMutex
	freed freed
}

// NewBehind returns d flushing itself that long after a write. failed takes
// what goes wrong with a flush, which is then tried again.
func NewBehind(d Backing, after time.Duration, failed func(error)) *Behind {
	return &Behind{Backing: d, after: after, failed: failed}
}

// NewScratchBehind is NewBehind for a disk that is thrown away, which is not
// flushed: it only gives space back.
func NewScratchBehind(d Backing, after time.Duration, failed func(error)) *Behind {
	return &Behind{Backing: d, after: after, failed: failed, scratch: true}
}

// WriteAt writes to the disk.
func (b *Behind) WriteAt(p []byte, off int64) (int, error) {
	b.gate.RLock()
	b.freed.used(off, int64(len(p)))
	n, err := b.Backing.WriteAt(p, off)
	b.gate.RUnlock()
	if !b.scratch {
		b.soon()
	}
	return n, err
}

// Free takes note that what the n bytes at off hold is of no more use.
func (b *Behind) Free(off, n int64) error {
	if b.freed.add(off, n) {
		b.soon()
	}
	return nil
}

// soon has a flush come, if none is to already.
func (b *Behind) soon() {
	if !b.dirty.Load() && !b.dirty.Swap(true) {
		b.later()
	}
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

// Sync flushes what was written before it, and gives back what was freed.
func (b *Behind) Sync() error {
	b.flush.Lock()
	defer b.flush.Unlock()
	// A write that ends from here on arms the next flush.
	b.dirty.Store(false)
	before := b.freed.mark()
	var err error
	if !b.scratch {
		err = b.Backing.Sync()
	}
	if err == nil {
		err = b.giveBack(before)
	}
	if err != nil {
		b.soon()
	}
	return err
}

// giveBack gives back the clusters that were wholly free as mark returned
// before, and still are.
func (b *Behind) giveBack(before uint64) error {
	z, ok := b.Backing.(zeroer)
	if !ok {
		return nil
	}
	give := func(r freeRun) (bool, error) {
		b.gate.Lock()
		defer b.gate.Unlock()
		if !b.freed.take(r, before) {
			return false, nil
		}
		return true, z.Zero(r.at*freeCluster, r.n*freeCluster)
	}
	for _, r := range b.freed.runs(before) {
		whole, err := give(r)
		// Written to in part since: what is left of it.
		for c := r.at; !whole && err == nil && c < r.at+r.n; c++ {
			_, err = give(freeRun{c, 1})
		}
		if err != nil {
			return err
		}
	}
	return nil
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
