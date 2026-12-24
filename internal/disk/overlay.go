package disk

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
)

// Backing is the file an Overlay keeps its writes in: a File.
type Backing interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
}

// Overlay is a disk that reads as a base, which it never writes, but where
// it was written to: a container's writable layer over its image's root,
// for a guest that has no overlay file system of its own.
//
// What is written goes, in clusters, to a sparse file: a header, two maps
// of the clusters it has, and the clusters, each at its own place, so that
// the file takes the space of what was written. The first write to a
// cluster takes the rest of it from the base.
//
// The first map says a cluster is there as soon as it was written, and is
// right for as long as Windows runs: its cache has the file's writes,
// though the runwhp that made them was killed. Should Windows itself stop,
// the map may have reached the disk before the cluster it speaks of. The
// second is written by Sync alone, once the clusters are on the disk, and
// is what counts after that: what was written since then may be lost, as on
// any disk, but nothing else.
type Overlay struct {
	base io.ReaderAt
	f    Backing
	size int64
	keep bool

	present []atomic.Uint64 // the clusters f has
	locks   [overlayLocks]sync.Mutex

	mapMu   sync.Mutex // orders the first map's writes
	syncMu  sync.Mutex // guards synced
	synced  []uint64   // the second map
	mapSize int64
}

const (
	overlayCluster = 64 << 10
	// overlayLocks is how many locks the clusters not written yet share,
	// and overlayRun how many such one write takes at once.
	overlayLocks = 64
	overlayRun   = 32

	overlayMagic  = "rwhpovl1"
	overlayHeader = 64 << 10
	overlayID     = 24 // in the header: the base's
	overlayBoot   = 56 // when Windows started, in seconds since the epoch
	// sameBoot is how far two of those may be apart and be the same: they
	// are worked out from clocks that are set.
	sameBoot = 10
)

// ErrOverlay means a writable layer is not one of the image's.
var ErrOverlay = errors.New("the writable layer is damaged, or is another image's")

// OverlaySize is how large the file of an overlay over size bytes is.
func OverlaySize(size int64) int64 { return overlayHeader + 2*overlayMapSize(size) + size }

// overlayMapSize is a map's size in the file: a bit for each cluster, in
// whole clusters.
func overlayMapSize(size int64) int64 {
	words := (size/overlayCluster + 64) / 64
	return (words*8 + overlayCluster - 1) &^ (overlayCluster - 1)
}

// NewOverlay makes an overlay over base, whose size is a multiple of 64 KiB,
// in f, a new file of OverlaySize(size) zeros. id names the base, and boot
// is BootTime. Without keep it lasts only as long as f is open: no map is
// kept in it.
func NewOverlay(base io.ReaderAt, size int64, f Backing, id [32]byte, boot int64, keep bool) (*Overlay, error) {
	o, err := newOverlay(base, size, f, keep)
	if err != nil || !keep {
		return o, err
	}
	return o, o.writeHeader(id, boot)
}

func newOverlay(base io.ReaderAt, size int64, f Backing, keep bool) (*Overlay, error) {
	if size <= 0 || size%overlayCluster != 0 {
		return nil, fmt.Errorf("an overlay over %d bytes", size)
	}
	words := (size/overlayCluster + 63) / 64
	return &Overlay{base: base, f: f, size: size, keep: keep, present: make([]atomic.Uint64, words), synced: make([]uint64, words),
		mapSize: overlayMapSize(size)}, nil
}

// OpenOverlay opens the overlay a NewOverlay made, over the same base.
func OpenOverlay(base io.ReaderAt, size int64, f Backing, id [32]byte, boot int64) (*Overlay, error) {
	o, err := newOverlay(base, size, f, true)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 4096)
	if _, err := f.ReadAt(head, 0); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOverlay, err)
	}
	if string(head[:8]) != overlayMagic || binary.LittleEndian.Uint64(head[8:]) != uint64(size) || !bytes.Equal(head[overlayID:overlayID+32], id[:]) {
		return nil, ErrOverlay
	}
	buf := make([]byte, 8*len(o.synced))
	if _, err := f.ReadAt(buf, overlayHeader+o.mapSize); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOverlay, err)
	}
	for i := range o.synced {
		o.synced[i] = binary.LittleEndian.Uint64(buf[8*i:])
	}
	was := int64(binary.LittleEndian.Uint64(head[overlayBoot:]))
	if d := was - boot; -sameBoot <= d && d <= sameBoot {
		if _, err := f.ReadAt(buf, overlayHeader); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrOverlay, err)
		}
		for i := range o.present {
			o.present[i].Store(binary.LittleEndian.Uint64(buf[8*i:]) | o.synced[i])
		}
		return o, nil
	}
	// Windows has started since: the second map counts, and the first is
	// made to say the same before it may be believed again.
	for i := range o.present {
		o.present[i].Store(o.synced[i])
	}
	if _, err := f.WriteAt(buf, overlayHeader); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	return o, o.writeHeader(id, boot)
}

// OverlayBase reads the name of the base that the overlay in f was made over.
func OverlayBase(f io.ReaderAt) (id [32]byte, err error) {
	head := make([]byte, 4096)
	if _, err := f.ReadAt(head, 0); err != nil {
		return id, fmt.Errorf("%w: %v", ErrOverlay, err)
	}
	if string(head[:8]) != overlayMagic {
		return id, ErrOverlay
	}
	copy(id[:], head[overlayID:])
	return id, nil
}

// ReadOverlay opens an overlay that nothing writes to any more, whose last
// Sync came after its last write, to be read by any number at once.
func ReadOverlay(base io.ReaderAt, size int64, f io.ReaderAt, id [32]byte) (*Overlay, error) {
	if got, err := OverlayBase(f); err != nil || got != id {
		return nil, cmp.Or(err, ErrOverlay)
	}
	o, err := newOverlay(base, size, readOnly{f}, true)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 8*len(o.synced))
	if _, err := f.ReadAt(buf, overlayHeader+o.mapSize); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOverlay, err)
	}
	for i := range o.present {
		o.present[i].Store(binary.LittleEndian.Uint64(buf[8*i:]))
	}
	return o, nil
}

// Reading is a disk that is only read.
func Reading(r io.ReaderAt) Backing { return readOnly{r} }

type readOnly struct{ io.ReaderAt }

var errReadOnly = errors.New("the overlay is only read")

func (readOnly) WriteAt([]byte, int64) (int, error) { return 0, errReadOnly }
func (readOnly) Sync() error                        { return nil }

// Merge writes to dst every cluster that any of the overlays parts has, as
// top, which lies over them all, reads: over their lowest base, dst then
// reads as top does.
func Merge(dst *Overlay, top io.ReaderAt, parts []*Overlay) error {
	buf := make([]byte, overlayRun*overlayCluster)
	count := dst.size / overlayCluster
	has := func(c int64) bool {
		return c < count && slices.ContainsFunc(parts, func(o *Overlay) bool { return o.has(c) })
	}
	for c := int64(0); c < count; c++ {
		n := int64(0)
		for n < overlayRun && has(c+n) {
			n++
		}
		if n == 0 {
			continue
		}
		p := buf[:n*overlayCluster]
		if _, err := top.ReadAt(p, c*overlayCluster); err != nil && err != io.EOF {
			return err
		}
		if _, err := dst.WriteAt(p, c*overlayCluster); err != nil {
			return err
		}
		c += n - 1
	}
	return nil
}

func (o *Overlay) writeHeader(id [32]byte, boot int64) error {
	head := make([]byte, 4096)
	copy(head, overlayMagic)
	binary.LittleEndian.PutUint64(head[8:], uint64(o.size))
	binary.LittleEndian.PutUint32(head[16:], overlayCluster)
	copy(head[overlayID:], id[:])
	binary.LittleEndian.PutUint64(head[overlayBoot:], uint64(boot))
	if _, err := o.f.WriteAt(head, 0); err != nil {
		return err
	}
	return o.f.Sync()
}

// Size is the disk's size in bytes.
func (o *Overlay) Size() int64 { return o.size }

func (o *Overlay) has(c int64) bool { return o.present[c/64].Load()>>(c%64)&1 != 0 }

// at is where the disk's byte off is in the file, if the file has it.
func (o *Overlay) at(off int64) int64 { return overlayHeader + 2*o.mapSize + off }

// span is how much of n bytes at off lies in clusters that the file all has,
// or all has not, as it says.
func (o *Overlay) span(off, n int64) (int64, bool) {
	c := off / overlayCluster
	has := o.has(c)
	end := (c + 1) * overlayCluster
	for end < off+n && o.has(end/overlayCluster) == has {
		end += overlayCluster
	}
	return min(n, end-off), has
}

func (o *Overlay) inside(n int, off int64) bool {
	return off >= 0 && int64(n) <= o.size && off <= o.size-int64(n)
}

// ReadAt reads the disk.
func (o *Overlay) ReadAt(p []byte, off int64) (int, error) {
	if !o.inside(len(p), off) {
		return 0, io.EOF
	}
	done := 0
	for done < len(p) {
		at := off + int64(done)
		n, has := o.span(at, int64(len(p)-done))
		var err error
		if part := p[done : done+int(n)]; has {
			_, err = o.f.ReadAt(part, o.at(at))
		} else {
			_, err = o.base.ReadAt(part, at)
		}
		if err != nil && err != io.EOF {
			return done, err
		}
		done += int(n)
	}
	return done, nil
}

// WriteAt writes the disk.
func (o *Overlay) WriteAt(p []byte, off int64) (int, error) {
	if !o.inside(len(p), off) {
		return 0, io.ErrShortWrite
	}
	done := 0
	for done < len(p) {
		at := off + int64(done)
		n, has := o.span(at, int64(len(p)-done))
		var err error
		if has {
			_, err = o.f.WriteAt(p[done:done+int(n)], o.at(at))
		} else {
			n, err = o.writeNew(p[done:done+int(n)], at)
		}
		if err != nil {
			return done, err
		}
		done += int(n)
	}
	return done, nil
}

// writeNew writes p at off, in clusters the file did not have a moment ago,
// and returns how much of it it wrote: a cluster in part, or some whole
// ones.
func (o *Overlay) writeNew(p []byte, off int64) (int64, error) {
	c, within := off/overlayCluster, off%overlayCluster
	count := int64(1)
	if within == 0 {
		count = max(1, min(int64(len(p))/overlayCluster, overlayRun))
	}
	n := min(int64(len(p)), count*overlayCluster-within)
	// The locks in one order, so that two writes never wait for each other.
	locks := make([]int, count)
	for i := range locks {
		locks[i] = int(c+int64(i)) % overlayLocks
	}
	slices.Sort(locks)
	for _, l := range locks {
		o.locks[l].Lock()
		defer o.locks[l].Unlock()
	}
	if n == count*overlayCluster {
		if _, err := o.f.WriteAt(p[:n], o.at(off)); err != nil {
			return 0, err
		}
		return n, o.mark(c, count)
	}
	if o.has(c) { // another write got here first
		_, err := o.f.WriteAt(p[:n], o.at(off))
		return n, err
	}
	whole := make([]byte, overlayCluster)
	if _, err := o.base.ReadAt(whole, c*overlayCluster); err != nil && err != io.EOF {
		return 0, err
	}
	copy(whole[within:], p[:n])
	if _, err := o.f.WriteAt(whole, o.at(c*overlayCluster)); err != nil {
		return 0, err
	}
	return n, o.mark(c, 1)
}

// mark says the file has n clusters from c on: first in its map, and only
// then to other writes, which do not look at the map.
func (o *Overlay) mark(c, n int64) error {
	first, last := c/64, (c+n-1)/64
	add := func(w int64) uint64 {
		var bits uint64
		for i := max(c, w*64); i < min(c+n, (w+1)*64); i++ {
			bits |= 1 << (i % 64)
		}
		return bits
	}
	if o.keep {
		o.mapMu.Lock()
		defer o.mapMu.Unlock()
		buf := make([]byte, 0, 8*(last-first+1))
		for w := first; w <= last; w++ {
			buf = binary.LittleEndian.AppendUint64(buf, o.present[w].Load()|add(w))
		}
		if _, err := o.f.WriteAt(buf, overlayHeader+8*first); err != nil {
			return err
		}
	}
	for w := first; w <= last; w++ {
		o.present[w].Or(add(w))
	}
	return nil
}

// zeroer is a Backing that makes a range read as zeros, and gives its space
// back: a File.
type zeroer interface{ Zero(off, n int64) error }

// Zero gives back the space of the clusters that lie whole within the n
// bytes at off, whose contents are of no more use: those the file has read
// as zeros from then on, and those of the base as they did. Nothing may be
// written there meanwhile.
func (o *Overlay) Zero(off, n int64) error {
	z, ok := o.f.(zeroer)
	if !ok || !o.inside(0, off) || n < 0 || n > o.size-off {
		return nil
	}
	first, end := (off+overlayCluster-1)/overlayCluster, (off+n)/overlayCluster
	for c := first; c < end; {
		run, has := o.span(c*overlayCluster, (end-c)*overlayCluster)
		if has {
			if err := z.Zero(o.at(c*overlayCluster), run); err != nil {
				return err
			}
		}
		c += run / overlayCluster
	}
	return nil
}

// Sync makes what was written durable.
func (o *Overlay) Sync() error {
	if !o.keep {
		return o.f.Sync()
	}
	o.syncMu.Lock()
	defer o.syncMu.Unlock()
	// The clusters there before the flush are on the disk after it.
	now := make([]uint64, len(o.present))
	for i := range now {
		now[i] = o.present[i].Load()
	}
	if err := o.f.Sync(); err != nil {
		return err
	}
	if slices.Equal(now, o.synced) {
		return nil
	}
	// The words that changed, at once if they are few apart.
	first, last := 0, len(now)-1
	for now[first] == o.synced[first] {
		first++
	}
	for now[last] == o.synced[last] {
		last--
	}
	buf := make([]byte, 0, 8*(last-first+1))
	for _, w := range now[first : last+1] {
		buf = binary.LittleEndian.AppendUint64(buf, w)
	}
	if _, err := o.f.WriteAt(buf, overlayHeader+o.mapSize+8*int64(first)); err != nil {
		return err
	}
	if err := o.f.Sync(); err != nil {
		return err
	}
	o.synced = now
	return nil
}
