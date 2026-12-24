package disk

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
)

// memory is a Backing in memory, which can lose power: what was written
// since the last Sync then reached the disk or not, each sector by itself.
type memory struct {
	mu    sync.Mutex
	now   []byte
	disk  []byte // as of the last Sync
	dirty map[int64]bool
	// zeroed is how much Zero gave back.
	zeroed int64
}

const sector = 512

func newMemory(n int64) *memory {
	return &memory{now: make([]byte, n), disk: make([]byte, n), dirty: map[int64]bool{}}
}

func (m *memory) ReadAt(p []byte, off int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := copy(p, m.now[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m *memory) WriteAt(p []byte, off int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for s := off / sector; s <= (off+int64(len(p))-1)/sector; s++ {
		m.dirty[s] = true
	}
	return copy(m.now[off:], p), nil
}

func (m *memory) Sync() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for s := range m.dirty {
		copy(m.disk[s*sector:(s+1)*sector], m.now[s*sector:])
	}
	clear(m.dirty)
	return nil
}

// Zero is on the disk at once, as the space a file gives back may be, though
// what was written before it is not.
func (m *memory) Zero(off, n int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.now[off : off+n])
	clear(m.disk[off : off+n])
	for s := off / sector; s < (off+n)/sector; s++ {
		delete(m.dirty, s)
	}
	m.zeroed += n
	return nil
}

func (m *memory) losePower(rng *rand.Rand) {
	for s := range m.dirty {
		if rng.IntN(2) == 0 {
			copy(m.disk[s*sector:(s+1)*sector], m.now[s*sector:])
		}
	}
	copy(m.now, m.disk)
	clear(m.dirty)
}

const testSize = 40 * overlayCluster

func testBase(seed byte) []byte {
	b := make([]byte, testSize)
	rand.NewChaCha8([32]byte{seed}).Read(b)
	return b
}

// TestOverlay writes at random, beside a plain copy, and reopens the
// overlay as after its runwhp was killed, or after the host lost power: then
// what was synced has to be there, and every sector written since is as it
// was, or as it was written.
func TestOverlay(t *testing.T) {
	for seed := range uint64(60) {
		rng := rand.New(rand.NewPCG(seed, 60))
		base := testBase(byte(seed))
		id, boot := [32]byte{1, byte(seed)}, int64(1000)
		f := newMemory(OverlaySize(testSize))
		o, err := NewOverlay(bytes.NewReader(base), testSize, f, id, boot, true)
		if err != nil {
			t.Fatal(err)
		}
		model := bytes.Clone(base)
		synced := bytes.Clone(model)
		since := map[int64][][]byte{} // what each sector was written since the last sync
		check := func(when string) {
			t.Helper()
			got := make([]byte, testSize)
			if _, err := o.ReadAt(got, 0); err != nil || !bytes.Equal(got, model) {
				t.Fatalf("seed %d, %s: the disk differs, %v", seed, when, err)
			}
		}
		for step := range 120 {
			switch r := rng.IntN(20); {
			case r < 14:
				n := (1 + rng.Int64N(16)) * sector
				if r < 3 {
					n = (1 + rng.Int64N(6*overlayCluster/sector)) * sector
				}
				off := rng.Int64N((testSize-n)/sector+1) * sector
				p := make([]byte, n)
				for i := range p {
					p[i] = byte(rng.Uint32())
				}
				if _, err := o.WriteAt(p, off); err != nil {
					t.Fatal(err)
				}
				copy(model[off:], p)
				for s := range n / sector {
					since[off/sector+s] = append(since[off/sector+s], p[s*sector:(s+1)*sector])
				}
			case r < 17:
				if err := o.Sync(); err != nil {
					t.Fatal(err)
				}
				copy(synced, model)
				clear(since)
			case r < 19:
				if o, err = OpenOverlay(bytes.NewReader(base), testSize, f, id, boot+rng.Int64N(5)); err != nil {
					t.Fatal(err)
				}
				check("after a kill")
			default:
				f.losePower(rng)
				boot += 1000
				if o, err = OpenOverlay(bytes.NewReader(base), testSize, f, id, boot); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, testSize)
				if _, err := o.ReadAt(got, 0); err != nil {
					t.Fatal(err)
				}
				for s := range int64(testSize / sector) {
					g := got[s*sector : (s+1)*sector]
					ok := bytes.Equal(g, synced[s*sector:(s+1)*sector])
					for _, w := range since[s] {
						ok = ok || bytes.Equal(g, w)
					}
					if !ok {
						t.Fatalf("seed %d, step %d: sector %d is neither as synced nor as written since", seed, step, s)
					}
				}
				copy(model, got)
				o.Sync()
				copy(synced, model)
				clear(since)
			}
		}
		check("at the end")
	}
}

// TestOverlayParallel has many write their own sectors, beside each other in
// the same clusters, at once.
func TestOverlayParallel(t *testing.T) {
	base := testBase(7)
	f := newMemory(OverlaySize(testSize))
	o, err := NewOverlay(bytes.NewReader(base), testSize, f, [32]byte{}, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(base)
	var wg sync.WaitGroup
	const writers = 16
	for w := range int64(writers) {
		wg.Go(func() {
			p := bytes.Repeat([]byte{byte(w + 1)}, sector)
			for s := w; s < testSize/sector; s += writers {
				if s%3 == 0 {
					continue // the base's
				}
				o.WriteAt(p, s*sector)
				if s%97 == 0 {
					o.Sync()
				}
			}
		})
	}
	wg.Wait()
	for s := range int64(testSize / sector) {
		if s%3 != 0 {
			copy(want[s*sector:(s+1)*sector], bytes.Repeat([]byte{byte(s%writers + 1)}, sector))
		}
	}
	got := make([]byte, testSize)
	if _, err := o.ReadAt(got, 0); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the disk differs, %v", err)
	}
}

func TestOverlayRefused(t *testing.T) {
	base := bytes.NewReader(testBase(1))
	if _, err := NewOverlay(base, testSize+1, newMemory(OverlaySize(testSize)), [32]byte{}, 0, true); err == nil {
		t.Error("a size that is no number of clusters was taken")
	}
	f := newMemory(OverlaySize(testSize))
	if _, err := OpenOverlay(base, testSize, f, [32]byte{}, 0); !errors.Is(err, ErrOverlay) {
		t.Errorf("zeros were opened: %v", err)
	}
	o, err := NewOverlay(base, testSize, f, [32]byte{1}, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenOverlay(base, testSize, f, [32]byte{2}, 0); !errors.Is(err, ErrOverlay) {
		t.Errorf("another image's was opened: %v", err)
	}
	for _, off := range []int64{-1, testSize, testSize - 1, 1<<63 - 1} {
		if _, err := o.WriteAt([]byte{1, 2}, off); err == nil {
			t.Errorf("a write at %d was taken", off)
		}
		if _, err := o.ReadAt([]byte{1, 2}, off); err == nil {
			t.Errorf("a read at %d was taken", off)
		}
	}
}

// FuzzOverlay writes, reads, syncs and reopens as its input says, beside a
// plain copy.
func FuzzOverlay(f *testing.F) {
	f.Add([]byte{0, 1, 0, 9, 1, 0, 2, 0, 3, 0, 0, 200, 1, 255, 3, 0, 4, 0})
	f.Add([]byte{0, 127, 0, 200, 2, 0, 0, 127, 128, 200, 4, 0, 0, 0, 0, 1})
	f.Add([]byte("208\xc81000220\xf10000"))
	base := testBase(9)
	f.Fuzz(func(t *testing.T, in []byte) {
		file := newMemory(OverlaySize(testSize))
		o, err := NewOverlay(bytes.NewReader(base), testSize, file, [32]byte{}, 0, true)
		if err != nil {
			t.Fatal(err)
		}
		model := bytes.Clone(base)
		boot := int64(0)
		for i := 0; len(in) >= 4 && i < 200; i++ {
			off := int64(in[1])<<8 | int64(in[2])
			off = off * sector % testSize
			n := min((int64(in[3])+1)*sector, testSize-off)
			switch in[0] % 6 {
			case 5: // whole clusters are free, and read as they like
				if err := o.Zero(off, n); err != nil {
					t.Fatal(err)
				}
				c, end := (off+overlayCluster-1)/overlayCluster*overlayCluster, (off+n)/overlayCluster*overlayCluster
				if c < end {
					if _, err := o.ReadAt(model[c:end], c); err != nil {
						t.Fatal(err)
					}
				}
			case 0:
				p := bytes.Repeat([]byte{byte(i + 1)}, int(n))
				o.WriteAt(p, off)
				copy(model[off:], p)
			case 1:
				p := make([]byte, n)
				if _, err := o.ReadAt(p, off); err != nil || !bytes.Equal(p, model[off:off+n]) {
					t.Fatalf("a read of %d at %d differs, %v", n, off, err)
				}
			case 2:
				o.Sync()
			default:
				if in[0]%6 == 4 { // Windows restarts, in good order
					o.Sync()
					boot += 100
				}
				if o, err = OpenOverlay(bytes.NewReader(base), testSize, file, [32]byte{}, boot); err != nil {
					t.Fatal(err)
				}
			}
			in = in[4:]
		}
		got := make([]byte, testSize)
		if _, err := o.ReadAt(got, 0); err != nil || !bytes.Equal(got, model) {
			t.Fatalf("the disk differs, %v", err)
		}
		// Only to be read, once it is synced.
		o.Sync()
		if o, err = ReadOverlay(bytes.NewReader(base), testSize, file, [32]byte{}); err != nil {
			t.Fatal(err)
		}
		if _, err := o.ReadAt(got, 0); err != nil || !bytes.Equal(got, model) {
			t.Fatalf("opened to be read, the disk differs, %v", err)
		}
	})
}
