package disk

import (
	"bytes"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
	"time"
)

// TestFreed frees and writes at random on an overlay that flushes itself:
// what was written reads as it was, unless it was freed since, and what is
// free for good is given back.
func TestFreed(t *testing.T) {
	base := testBase(3)
	for seed := range uint64(100) {
		rng := rand.New(rand.NewPCG(seed, 62))
		file := newMemory(OverlaySize(testSize))
		o, err := NewOverlay(bytes.NewReader(base), testSize, file, [32]byte{}, 0, true)
		if err != nil {
			t.Fatal(err)
		}
		b := NewBehind(o, time.Hour, func(error) {})
		if seed%2 == 1 {
			b = NewScratchBehind(o, time.Hour, func(error) {})
		}
		model := bytes.Clone(base)
		free := make([]bool, testSize/sector)
		for step := range 400 {
			off := rng.Int64N(testSize/sector) * sector
			n := min(int64(1+rng.IntN(300))*sector, testSize-off)
			switch rng.IntN(6) {
			case 0, 1:
				p := bytes.Repeat([]byte{byte(step)}, int(n))
				if _, err := b.WriteAt(p, off); err != nil {
					t.Fatal(err)
				}
				copy(model[off:], p)
				for s := off / sector; s < (off+n)/sector; s++ {
					free[s] = false
				}
			case 2, 3:
				b.Free(off, n)
				for s := off / sector; s < (off+n)/sector; s++ {
					free[s] = true
				}
			case 4:
				if err := b.Sync(); err != nil {
					t.Fatal(err)
				}
			case 5:
				got := make([]byte, n)
				if _, err := b.ReadAt(got, off); err != nil && err != io.EOF {
					t.Fatal(err)
				}
				for s := off / sector; s < (off+n)/sector; s++ {
					if at := s*sector - off; !free[s] && !bytes.Equal(got[at:at+sector], model[s*sector:(s+1)*sector]) {
						t.Fatalf("seed %d, step %d: sector %d is not as it was written", seed, step, s)
					}
				}
			}
		}
		b.Free(0, testSize)
		was := file.zeroed
		b.Close()
		held := int64(0)
		for c := range int64(testSize / overlayCluster) {
			if o.has(c) {
				held++
			}
		}
		if got := file.zeroed - was; got != held*overlayCluster {
			t.Errorf("seed %d: all is free, and %d bytes of %d clusters were given back", seed, got, held)
		}
		b.freed.mu.Lock()
		if len(b.freed.clusters)+len(b.freed.whole) != 0 {
			t.Errorf("seed %d: %d clusters are still noted", seed, len(b.freed.clusters))
		}
		b.freed.mu.Unlock()
	}
}

// TestFreedPower has the host lose power at any time: if the disk does not
// say yet that a file is gone, the file is whole.
func TestFreedPower(t *testing.T) {
	const file, note = 4 * freeCluster, 0 // where they are
	gone, kept := 0, 0
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 63))
		m := newMemory(16 * freeCluster)
		b := NewBehind(m, time.Hour, func(error) {})
		data := bytes.Repeat([]byte{7}, 3*freeCluster)
		b.WriteAt(data, file)
		b.WriteAt(bytes.Repeat([]byte{1}, sector), note)
		b.Sync()
		// The file is removed: first its name, then what it held is free.
		b.WriteAt(bytes.Repeat([]byte{2}, sector), note)
		b.Free(file, int64(len(data)))
		if rng.IntN(2) == 0 {
			b.WriteAt([]byte("other"), 9*freeCluster)
		}
		switch rng.IntN(3) {
		case 0:
			b.Sync()
		case 1:
			// A flush that the power goes in: nothing is given back.
			b.Backing = failing{m}
			b.Sync()
		}
		m.losePower(rng)
		got := make([]byte, len(data))
		m.ReadAt(got, file)
		if m.now[note] == 2 {
			gone++
		} else if kept++; !bytes.Equal(got, data) {
			t.Fatalf("seed %d: the file is still there, and its contents are not", seed)
		}
	}
	if gone < 50 || kept < 50 {
		t.Errorf("%d files gone, %d kept: not much of a test", gone, kept)
	}
}

type failing struct{ *memory }

func (failing) Sync() error { return io.ErrUnexpectedEOF }

// TestFreedRace writes to what was just freed while it is given back.
func TestFreedRace(t *testing.T) {
	m := newMemory(64 * freeCluster)
	b := NewBehind(m, time.Microsecond, func(err error) { t.Error(err) })
	var wg sync.WaitGroup
	for g := range int64(4) {
		wg.Go(func() {
			p, got := make([]byte, 2*freeCluster), make([]byte, 2*freeCluster)
			off := g * 16 * freeCluster
			for i := range 300 {
				for k := range p {
					p[k] = byte(i)
				}
				b.WriteAt(p, off)
				b.Free(off, int64(len(p)))
				b.WriteAt(p, off)
				if i%8 == 0 {
					time.Sleep(50 * time.Microsecond)
				}
				if b.ReadAt(got, off); !bytes.Equal(got, p) {
					t.Errorf("round %d: what was written is gone", i)
					return
				}
			}
		})
	}
	wg.Wait()
	b.Close()
}
