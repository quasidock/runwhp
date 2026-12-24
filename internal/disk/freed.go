package disk

import (
	"slices"
	"sync"
	"sync/atomic"
)

const (
	// freeCluster is the least a sparse file gives back, 64 KiB on NTFS, and
	// freeBlock how finely what is free of one is known: a UFS fragment.
	freeCluster = 64 << 10
	freeBlock   = 4 << 10
	allFree     = 1<<(freeCluster/freeBlock) - 1
	// maxFreed bounds the clusters known to be free in part, or whole and not
	// given back yet; what is freed beyond them is not given back.
	maxFreed = 1 << 18
	// maxFreeRun is how many clusters are given back at once, while no write
	// goes on.
	maxFreeRun = 256
)

// freed is what a guest has freed of a disk, and not written to since, by
// cluster: a guest frees files one by one, in parts of clusters.
type freed struct {
	some atomic.Bool // if not, there is nothing to look up

	mu       sync.Mutex
	now      uint64 // counts mark's calls
	clusters map[int64]freeBits
	whole    map[int64]bool // those wholly free
}

type freeBits struct {
	blocks uint16
	at     uint64 // now, as the last of them was freed
}

// blocks calls f with each cluster that the n bytes at off touch, and which
// of its blocks they hold whole, or if touched is set, in part.
func blocks(off, n int64, touched bool, f func(c int64, bits uint16)) {
	first, end := off/freeBlock, (off+n)/freeBlock // of the blocks, end past the last
	if touched {
		end = (off + n + freeBlock - 1) / freeBlock
	} else {
		first = (off + freeBlock - 1) / freeBlock
	}
	const per = freeCluster / freeBlock
	for b := first; b < end; {
		c := b / per
		to := min(end, (c+1)*per)
		bits := uint32(1)<<(to-c*per) - uint32(1)<<(b-c*per)
		f(c, uint16(bits))
		b = to
	}
}

// add notes that the n bytes at off are free, and reports whether a whole
// cluster now is.
func (f *freed) add(off, n int64) (whole bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clusters == nil {
		f.clusters, f.whole = map[int64]freeBits{}, map[int64]bool{}
	}
	blocks(off, n, false, func(c int64, bits uint16) {
		e, ok := f.clusters[c]
		if !ok && len(f.clusters) >= maxFreed {
			return
		}
		e.blocks |= bits
		e.at = f.now
		f.clusters[c] = e
		if e.blocks == allFree {
			f.whole[c] = true
			whole = true
		}
	})
	f.some.Store(len(f.clusters) > 0)
	return whole
}

// used notes that the n bytes at off are being written.
func (f *freed) used(off, n int64) {
	if !f.some.Load() {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	blocks(off, n, true, func(c int64, bits uint16) {
		e, ok := f.clusters[c]
		if !ok {
			return
		}
		delete(f.whole, c)
		if e.blocks &^= bits; e.blocks == 0 {
			delete(f.clusters, c)
		} else {
			f.clusters[c] = e
		}
	})
	f.some.Store(len(f.clusters) > 0)
}

// mark tells what was freed before it from what is freed after.
func (f *freed) mark() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now++
	return f.now
}

// freeRun is a run of n clusters from at on.
type freeRun struct{ at, n int64 }

// runs are the clusters wholly free since before the mark before.
func (f *freed) runs(before uint64) []freeRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []int64
	for c := range f.whole {
		if f.clusters[c].at < before {
			all = append(all, c)
		}
	}
	slices.Sort(all)
	var runs []freeRun
	for _, c := range all {
		if last := len(runs) - 1; last >= 0 && runs[last].at+runs[last].n == c && runs[last].n < maxFreeRun {
			runs[last].n++
		} else {
			runs = append(runs, freeRun{c, 1})
		}
	}
	return runs
}

// take takes a run out, if it is all wholly free still.
func (f *freed) take(r freeRun, before uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := r.at; c < r.at+r.n; c++ {
		if !f.whole[c] || f.clusters[c].at >= before {
			return false
		}
	}
	for c := r.at; c < r.at+r.n; c++ {
		delete(f.whole, c)
		delete(f.clusters, c)
	}
	f.some.Store(len(f.clusters) > 0)
	return true
}
