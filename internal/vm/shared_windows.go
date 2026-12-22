//go:build windows

package vm

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"

	"github.com/quasidock/runwhp/internal/sharedmem"
	"github.com/quasidock/runwhp/internal/whp"
)

// sharedChunk is how much of the shared memory the guest's first touch of
// it commits and maps: less than of other memory, as a container's stream
// takes but a MiB of it.
const sharedChunk = 256 << 10

// sharedRegion is shared memory in the guest's physical memory, mapped a
// chunk at a time as the guest first touches it, as a region is.
type sharedRegion struct {
	gpa    uint64
	mem    *sharedmem.Memory
	part   *whp.Partition
	chunks []atomic.Uint32
	maps   atomic.Uint64
}

func (r *sharedRegion) contains(gpa uint64) bool {
	return r != nil && gpa >= r.gpa && gpa-r.gpa < r.mem.Size()
}

func (r *sharedRegion) fault(gpa uint64) error {
	i := (gpa - r.gpa) / sharedChunk
	for {
		switch r.chunks[i].Load() {
		case chunkMapped:
			return nil
		case chunkUnmapped:
			if !r.chunks[i].CompareAndSwap(chunkUnmapped, chunkBusy) {
				continue
			}
			host := r.mem.View() + uintptr(i*sharedChunk)
			err := whp.CommitMemory(host, sharedChunk)
			if err == nil {
				err = r.part.MapGpa(host, r.gpa+i*sharedChunk, sharedChunk, whp.MapRead|whp.MapWrite)
			}
			if err != nil {
				r.chunks[i].Store(chunkUnmapped)
				return fmt.Errorf("mapping shared memory at %#x: %w", r.gpa+i*sharedChunk, err)
			}
			r.chunks[i].Store(chunkMapped)
			r.maps.Add(1)
		default:
			runtime.Gosched() // another vCPU is mapping it
		}
	}
}

// addShared places mem past everything else in the guest's physical memory.
func (m *machine) addShared(base uint64, mem *sharedmem.Memory) (uint64, error) {
	gpa := base
	for _, r := range m.regions {
		gpa = max(gpa, r.gpa+r.size)
	}
	gpa = (gpa + RegionAlign - 1) &^ (RegionAlign - 1)
	r := &sharedRegion{gpa: gpa, mem: mem, part: m.part, chunks: make([]atomic.Uint32, mem.Size()/sharedChunk)}
	if !m.shared.CompareAndSwap(nil, r) {
		return 0, errors.New("the guest has shared memory already")
	}
	return gpa, nil
}

// MapShared places mem in the guest's physical memory, past its RAM, its
// hot-plug region and its read-only regions, all of which must be placed
// first, and returns its address. A guest has at most one. Once placed, mem
// is the machine's, which closes it when its partition has been deleted.
func (p *Prepared) MapShared(mem *sharedmem.Memory) (gpa uint64, err error) {
	if p.ran {
		return 0, errors.New("the machine has run")
	}
	return p.m.addShared(p.m.sharedBase, mem)
}

// MapShared is Prepared.MapShared for a guest that runs, which finds the
// memory once a device that names it is added to its bus.
func (p *Probe) MapShared(mem *sharedmem.Memory) (gpa uint64, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		return 0, errors.New("the guest is not running")
	}
	return p.m.addShared(p.m.sharedBase, mem)
}
