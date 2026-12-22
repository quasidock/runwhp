//go:build windows

package vm

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/whp"
)

// region is a read-only range of guest physical memory made of files'
// views and memory of its own. It is mapped into the guest a chunk at a
// time, the first time the guest touches the chunk, so that a boot pays
// for no more of it than it reads: mapping a file's view into the guest
// costs some 17 ms a GiB, and unmapping it as much again. Once the guest
// has booted, each chunk it has mapped is populated behind it, as the
// host's page faults a page at a time, as the guest reads, cost far more.
// The chunks an earlier boot read are mapped and populated ahead of the
// guest, while its kernel starts.
type region struct {
	gpa, size uint64
	pieces    []regionPiece
	spans     []RegionSpan
	views     []uintptr // each file span's view, else 0
	own       uintptr   // the region's own memory, reserved whole
	part      *whp.Partition
	chunks    []atomic.Uint32

	popq     chan uint64   // chunks to populate
	stop     chan struct{} // closed as the machine is freed
	booted   chan struct{} // closed once the guest has booted
	bootOnce sync.Once
	popDone  sync.WaitGroup

	bootMu     sync.Mutex
	bootFaults []uint64 // the chunks, by offset, the guest mapped before it booted

	faults, maps, ahead, populated atomic.Uint64
}

// MapRegion places a read-only region of size bytes, made of spans in
// order, in the guest's physical memory, past its RAM, its hot-plug region
// and any region placed before it, and returns its address. A file's span
// is a view of the file, so that the guest reads the host's own cached
// pages of it, which every guest that maps it shares; the rest is memory
// of this process. Each file stays open, read-only and shared only for
// reading, as a disk's file is, until the partition is deleted: it cannot
// be deleted or written meanwhile. The guest's writes to the region stop
// it. Linux maps such memory write-back only if MTRRs say so, as the boot
// registers do. The chunks at the offsets in ahead, what an earlier boot
// read of it, Result.RegionFaults, are mapped and populated straight away,
// in that order, behind the caller.
func (p *Prepared) MapRegion(size uint64, spans []RegionSpan, ahead []uint64) (gpa uint64, err error) {
	if p.ran {
		return 0, errors.New("the machine has run")
	}
	pieces, err := layoutRegion(size, spans)
	if err != nil {
		return 0, err
	}
	gpa = HotplugBase(p.plan.Memory) + p.plan.Hotplug
	for _, r := range p.m.regions {
		gpa = max(gpa, (r.gpa+r.size+RegionAlign-1)&^(RegionAlign-1))
	}
	var undo []func()
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
		}
	}()
	own, mem, err := whp.ReserveMemory(size)
	if err != nil {
		return 0, err
	}
	undo = append(undo, func() { whp.FreeMemory(own) })
	nChunks := (size + regionChunk - 1) / regionChunk
	r := &region{
		gpa: gpa, size: size, pieces: pieces, spans: spans, views: make([]uintptr, len(spans)), own: own,
		part:   p.m.part,
		chunks: make([]atomic.Uint32, nChunks),
		popq:   make(chan uint64, nChunks),
		stop:   make(chan struct{}),
		booted: make(chan struct{}),
	}
	for i, s := range spans {
		if s.Path != "" {
			if r.views[i], err = openView(s.Path, &undo); err != nil {
				return 0, err
			}
		} else if len(s.Data) > 0 {
			if err := whp.CommitMemory(own+uintptr(s.Off), uint64(len(s.Data))); err != nil {
				return 0, err
			}
			copy(mem[s.Off:], s.Data)
		}
	}
	p.m.regions = append(p.m.regions, r)
	r.popDone.Go(r.populator)
	if len(ahead) > 0 {
		ahead = slices.Clone(ahead)
		r.popDone.Go(func() { r.mapAhead(ahead) })
	}
	p.held = append(p.held, func() {
		close(r.stop)
		r.popDone.Wait()
	})
	// The views close once the partition's deletion has unmapped them,
	// behind it: unmapping what the guest read of them takes milliseconds.
	p.afterDelete = append(p.afterDelete, func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	})
	return gpa, nil
}

// openView maps a view of the whole file at path, read and execute, into
// this process. The file is opened to execute, as a view that the guest
// may run code from must be one of such a file.
func openView(path string, undo *[]func()) (uintptr, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var f windows.Handle
	for try := 0; ; try++ {
		f, err = windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_EXECUTE,
			windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || try == sharingRetries {
			break
		}
		time.Sleep(sharingDelay)
	}
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	*undo = append(*undo, func() { windows.CloseHandle(f) })
	m, err := windows.CreateFileMapping(f, nil, windows.PAGE_EXECUTE_READ, 0, 0, nil)
	if err != nil {
		return 0, &os.PathError{Op: "CreateFileMapping", Path: path, Err: err}
	}
	*undo = append(*undo, func() { windows.CloseHandle(m) })
	view, err := windows.MapViewOfFile(m, windows.FILE_MAP_READ|windows.FILE_MAP_EXECUTE, 0, 0, 0)
	if err != nil {
		return 0, &os.PathError{Op: "MapViewOfFile", Path: path, Err: err}
	}
	*undo = append(*undo, func() { windows.UnmapViewOfFile(view) })
	return view, nil
}

// sharingRetries and sharingDelay give a file another process holds only
// briefly, such as a scanner, a pull putting a layer in place or a prune
// trying to remove one, time to be let go, as disk.Open does.
const (
	sharingRetries = 3
	sharingDelay   = 100 * time.Millisecond
)

// regionAt returns the region gpa is in, or nil.
func (m *machine) regionAt(gpa uint64) *region {
	for _, r := range m.regions {
		if gpa >= r.gpa && gpa-r.gpa < r.size {
			return r
		}
	}
	return nil
}

// fault maps the chunk of the region at gpa, for a vCPU that exited
// because it was not mapped. A write is the guest's error.
func (r *region) fault(gpa uint64, write bool) error {
	r.faults.Add(1)
	i := (gpa - r.gpa) / regionChunk
	for {
		switch r.chunks[i].Load() {
		case chunkMapped:
			if write {
				return fmt.Errorf("the guest wrote to read-only memory at %#x", gpa)
			}
			return nil
		case chunkUnmapped:
			if !r.chunks[i].CompareAndSwap(chunkUnmapped, chunkBusy) {
				continue
			}
			if err := r.mapChunk(i); err != nil {
				r.chunks[i].Store(chunkUnmapped)
				return err
			}
			r.chunks[i].Store(chunkMapped)
			r.maps.Add(1)
			select {
			case <-r.booted:
			default:
				r.bootMu.Lock()
				r.bootFaults = append(r.bootFaults, i*regionChunk)
				r.bootMu.Unlock()
			}
			select {
			case r.popq <- i:
			default:
			}
		default:
			// Another vCPU is mapping it.
			runtime.Gosched()
		}
	}
}

// host returns where in this process piece p's bytes are.
func (r *region) host(p regionPiece) uintptr {
	if p.span < 0 {
		return r.own + uintptr(p.off)
	}
	return r.views[p.span] + uintptr(p.off-r.spans[p.span].Off)
}

func (r *region) mapChunk(i uint64) error {
	pieces := chunkPieces(r.pieces, r.size, i)
	for k, p := range pieces {
		var err error
		if p.span < 0 {
			err = whp.CommitMemory(r.host(p), p.n)
		}
		if err == nil {
			err = r.part.MapGpa(r.host(p), r.gpa+p.off, p.n, whp.MapRead|whp.MapExecute)
		}
		if err != nil {
			for _, q := range pieces[:k] {
				r.part.UnmapGpa(r.gpa+q.off, q.n)
			}
			return fmt.Errorf("mapping %#x bytes of read-only memory at %#x: %w", p.n, r.gpa+p.off, err)
		}
	}
	return nil
}

// mapAhead maps and populates the chunks at the offsets in ahead, in that
// order, unless the guest has mapped them first. It stops at the first
// failure: the guest maps what it needs itself.
func (r *region) mapAhead(ahead []uint64) {
	for _, off := range ahead {
		select {
		case <-r.stop:
			return
		default:
		}
		if off%regionChunk != 0 || off >= r.size {
			continue
		}
		i := off / regionChunk
		if !r.chunks[i].CompareAndSwap(chunkUnmapped, chunkBusy) {
			continue
		}
		if err := r.mapChunk(i); err != nil {
			r.chunks[i].Store(chunkUnmapped)
			return
		}
		r.chunks[i].Store(chunkMapped)
		r.maps.Add(1)
		r.ahead.Add(1)
		if r.populate(i) != nil {
			return
		}
	}
}

// populate populates the files' parts of chunk i, which is mapped.
func (r *region) populate(i uint64) error {
	for _, p := range chunkPieces(r.pieces, r.size, i) {
		if p.span < 0 {
			continue
		}
		if err := r.part.PopulateGpaRead(r.gpa+p.off, p.n); err != nil {
			return err
		}
	}
	r.populated.Add(1)
	return nil
}

// populator populates the files' parts of the chunks the guest has
// mapped, once it has booted: while it boots, populating would hold up
// its vCPUs' own mapping of the chunks it reads.
func (r *region) populator() {
	select {
	case <-r.stop:
		return
	case <-r.booted:
	}
	for {
		select {
		case <-r.stop:
			return
		case i := <-r.popq:
			if r.populate(i) != nil {
				return
			}
		}
	}
}

func (r *region) bootDone() {
	r.bootOnce.Do(func() {
		r.bootMu.Lock()
		defer r.bootMu.Unlock()
		close(r.booted)
	})
}

// bootFaulted returns the chunks, by offset, the guest mapped before it
// booted, in the order it did: for Result.RegionFaults.
func (r *region) bootFaulted() []uint64 {
	r.bootMu.Lock()
	defer r.bootMu.Unlock()
	return slices.Clone(r.bootFaults)
}

func (r *region) stats() string {
	return fmt.Sprintf("read-only memory at %#x: %d MiB, %d faults, %d of %d chunks mapped, %d ahead, %d populated",
		r.gpa, r.size>>20, r.faults.Load(), r.maps.Load(), len(r.chunks), r.ahead.Load(), r.populated.Load())
}
