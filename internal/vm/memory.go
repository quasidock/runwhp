package vm

import (
	"bytes"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/quasidock/runwhp/internal/boot"
)

// LowMemoryEnd is as far as guest RAM goes below 4 GiB: the virtio windows,
// the I/O APIC and the local APIC lie above it. The rest of the guest's RAM
// starts at boot.HighMemoryBase.
const LowMemoryEnd = 0xd0000000

// ChunkSize is the unit in which guest RAM is committed, mapped and given
// back.
const ChunkSize = 2 << 20

// splitMemory divides size bytes of guest RAM into what lies below
// LowMemoryEnd and what lies above boot.HighMemoryBase.
func splitMemory(size uint64) (low, high uint64) {
	low = min(size, LowMemoryEnd)
	return low, size - low
}

// HotplugAlign is what a hot-plug region's start and size are multiples
// of: Linux's memory blocks, on x86 with less than 64 GiB at boot, are 128
// MiB, and a whole GiB lets its direct map use 1 GiB pages.
const HotplugAlign = 1 << 30

// HotplugBase is where the hot-plug region of a guest with memory bytes of
// RAM starts: at the first whole GiB past its RAM, and at 4 GiB at least.
func HotplugBase(memory uint64) uint64 {
	_, high := splitMemory(memory)
	return (boot.HighMemoryBase + high + HotplugAlign - 1) &^ (HotplugAlign - 1)
}

// backing commits host memory to chunks of guest RAM and takes it back. It
// is called for distinct chunks from many goroutines at once.
type backing interface {
	// mapChunks commits the n bytes of chunks at gpa, a whole number of
	// them, and maps them into the guest.
	mapChunks(gpa, n uint64) error
	// unmapChunk unmaps the chunk at gpa and decommits it.
	unmapChunk(gpa uint64) error
	// discard tells the host that the n bytes at gpa, inside a mapped
	// chunk, need not be kept.
	discard(gpa, n uint64) error
}

// Chunk states. A chunk is busy while one goroutine maps or unmaps it.
const (
	chunkUnmapped = iota
	chunkBusy
	chunkMapped
)

// guestMemory is guest RAM: low bytes from address 0, high bytes from
// boot.HighMemoryBase, and a hot-plug region of plugSize bytes from plug,
// whose memory a virtio-mem device plugs. One reservation of host address
// space holds them all, so a guest physical address is also the offset of
// its byte in host; the holes between them are never backed.
//
// RAM is committed and mapped a chunk at a time, the first time the guest
// or a device touches the chunk, and given back a chunk at a time when the
// guest reports it free. No lock is held across the host's calls: each
// chunk's state changes by compare-and-swap.
type guestMemory struct {
	host           []byte
	low, high      uint64
	plug, plugSize uint64
	backing        backing
	chunks         []atomic.Uint32 // low RAM's chunks, then high RAM's, then the region's

	faults, maps, unmaps, discards atomic.Uint64
	discarded                      atomic.Uint64 // bytes of partial chunks
	mapped, peak                   atomic.Int64  // chunks
	prefaulted                     atomic.Uint64 // chunks

	// faulted is the chunks the guest first touched itself, in the order
	// it did, while recording: a boot's, which a later one can prefault.
	recMu     sync.Mutex
	recording bool
	faulted   []uint64
	// ahead is the chunks prefault mapped while recording, and unwritten
	// those of them that held only zeros as the boot ended, found by scan.
	ahead     []uint64
	unwritten []uint64
	scan      sync.WaitGroup
}

func newGuestMemory(host []byte, low, high, plug, plugSize uint64, b backing) *guestMemory {
	return &guestMemory{host: host, low: low, high: high, plug: plug, plugSize: plugSize, backing: b,
		chunks: make([]atomic.Uint32, (low+high+plugSize)/ChunkSize)}
}

// Contains reports whether the n bytes at guest physical address addr are
// all RAM, in one of its ranges: the hot-plug region counts, plugged or
// not.
func (g *guestMemory) Contains(addr, n uint64) bool {
	end := addr + n
	if end < addr {
		return false
	}
	return end <= g.low || g.high > 0 && addr >= boot.HighMemoryBase && end <= boot.HighMemoryBase+g.high ||
		g.plugSize > 0 && addr >= g.plug && end <= g.plug+g.plugSize
}

// chunk returns the index of the chunk holding addr, which is RAM.
func (g *guestMemory) chunk(addr uint64) int {
	switch {
	case addr < g.low:
		return int(addr / ChunkSize)
	case g.plugSize > 0 && addr >= g.plug:
		return int((g.low + g.high + addr - g.plug) / ChunkSize)
	}
	return int((g.low + addr - boot.HighMemoryBase) / ChunkSize)
}

// chunkAddr is the guest physical address of chunk i.
func (g *guestMemory) chunkAddr(i int) uint64 {
	switch a := uint64(i) * ChunkSize; {
	case a < g.low:
		return a
	case a >= g.low+g.high:
		return g.plug + a - g.low - g.high
	}
	return boot.HighMemoryBase + uint64(i)*ChunkSize - g.low
}

// Slice returns the n bytes of RAM at guest physical address addr, mapping
// the chunks they lie in first. It fails if they are not all RAM, or if
// the host cannot commit memory for them.
func (g *guestMemory) Slice(addr, n uint64) ([]byte, bool) {
	if !g.Contains(addr, n) {
		return nil, false
	}
	if g.ensure(addr, n) != nil {
		return nil, false
	}
	return g.host[addr : addr+n : addr+n], true
}

// ensure maps every chunk the n bytes of RAM at addr touch.
func (g *guestMemory) ensure(addr, n uint64) error {
	if n == 0 {
		return nil
	}
	for i, last := g.chunk(addr), g.chunk(addr+n-1); i <= last; i++ {
		if g.chunks[i].Load() == chunkMapped {
			continue
		}
		if err := g.mapChunk(i); err != nil {
			return err
		}
	}
	return nil
}

func (g *guestMemory) mapChunk(i int) error {
	for {
		switch g.chunks[i].Load() {
		case chunkMapped:
			return nil
		case chunkUnmapped:
			if !g.chunks[i].CompareAndSwap(chunkUnmapped, chunkBusy) {
				continue
			}
			if err := g.backing.mapChunks(g.chunkAddr(i), ChunkSize); err != nil {
				g.chunks[i].Store(chunkUnmapped)
				return fmt.Errorf("the host is out of memory to commit to the guest (%d MiB committed): %w",
					g.mapped.Load()*ChunkSize>>20, err)
			}
			g.chunks[i].Store(chunkMapped)
			g.maps.Add(1)
			g.recMu.Lock()
			if g.recording {
				g.faulted = append(g.faulted, g.chunkAddr(i))
			}
			g.recMu.Unlock()
			if n := g.mapped.Add(1); n > g.peak.Load() {
				g.raisePeak(n)
			}
			return nil
		default:
			// Another goroutine is mapping or unmapping it.
			runtime.Gosched()
		}
	}
}

func (g *guestMemory) raisePeak(n int64) {
	for {
		p := g.peak.Load()
		if n <= p || g.peak.CompareAndSwap(p, n) {
			return
		}
	}
}

// Fault maps the RAM an access at gpa touches, for a vCPU that exited
// because gpa was not mapped. An access can straddle two chunks, so the
// chunk of the access's last possible byte is mapped too. It reports
// whether gpa is RAM; if not, the access is a device's.
func (g *guestMemory) Fault(gpa uint64) (bool, error) {
	if !g.Contains(gpa, 1) {
		return false, nil
	}
	g.faults.Add(1)
	n := uint64(64) // the widest access an instruction makes
	for !g.Contains(gpa, n) {
		n--
	}
	return true, g.ensure(gpa, n)
}

// record starts or stops noting the chunks mapped as the loader or the guest
// first touches them, and returns those it noted.
func (g *guestMemory) record(on bool) []uint64 {
	g.recMu.Lock()
	defer g.recMu.Unlock()
	g.recording = on
	return slices.Clone(g.faulted)
}

// bootDone stops recording, as record(false) does, and starts finding the
// chunks prefault mapped that the boot has not written: they hold only the
// zeros the host committed them with. A profile cannot otherwise tell a
// prefaulted chunk the guest needed from one it did not, as neither
// faults. unwrittenChunks waits for the result.
func (g *guestMemory) bootDone() {
	g.recMu.Lock()
	defer g.recMu.Unlock()
	if !g.recording {
		return
	}
	g.recording = false
	ahead := slices.Clone(g.ahead)
	g.scan.Add(1)
	go func() {
		defer g.scan.Done()
		var zero []uint64
		for _, a := range ahead {
			// Busy while it is read, so that it is not unmapped under
			// the read; the guest's own accesses do not wait.
			i := g.chunk(a)
			if !g.chunks[i].CompareAndSwap(chunkMapped, chunkBusy) {
				continue
			}
			unwritten := allZero(g.host[a : a+ChunkSize])
			g.chunks[i].Store(chunkMapped)
			if unwritten {
				zero = append(zero, a)
			}
		}
		g.recMu.Lock()
		g.unwritten = zero
		g.recMu.Unlock()
	}()
}

// unwrittenChunks returns what bootDone found, once it has.
func (g *guestMemory) unwrittenChunks() []uint64 {
	g.scan.Wait()
	g.recMu.Lock()
	defer g.recMu.Unlock()
	return slices.Clone(g.unwritten)
}

var zeroPage [4096]byte

func allZero(b []byte) bool {
	for len(b) > 0 {
		n := min(len(b), len(zeroPage))
		if !bytes.Equal(b[:n], zeroPage[:n]) {
			return false
		}
		b = b[n:]
	}
	return true
}

// prefault maps the chunks at the guest physical addresses in addrs, in
// that order, before the guest touches them: what a boot faulted on, so
// that the next boots need not. Neighbouring chunks are mapped in one call,
// which costs a little less. A chunk mapped already, or being mapped, is
// passed over; stop ends it early. It stops at the first failure: the
// guest maps what it needs itself.
func (g *guestMemory) prefault(addrs []uint64, stop <-chan struct{}) {
	for k := 0; k < len(addrs); {
		select {
		case <-stop:
			return
		default:
		}
		if !g.Contains(addrs[k], ChunkSize) || addrs[k]%ChunkSize != 0 {
			k++
			continue
		}
		// Claim as many neighbours as are unmapped, up to 16 MiB.
		first := g.chunk(addrs[k])
		n := 0
		for k+n < len(addrs) && n < 8 && addrs[k+n] == addrs[k]+uint64(n)*ChunkSize && g.Contains(addrs[k+n], ChunkSize) &&
			g.chunks[first+n].CompareAndSwap(chunkUnmapped, chunkBusy) {
			n++
		}
		if n == 0 {
			k++
			continue
		}
		err := g.backing.mapChunks(addrs[k], uint64(n)*ChunkSize)
		for j := range n {
			if err != nil {
				g.chunks[first+j].Store(chunkUnmapped)
				continue
			}
			g.chunks[first+j].Store(chunkMapped)
		}
		if err != nil {
			return
		}
		g.maps.Add(uint64(n))
		g.prefaulted.Add(uint64(n))
		g.recMu.Lock()
		if g.recording {
			for j := range n {
				g.ahead = append(g.ahead, addrs[k]+uint64(j)*ChunkSize)
			}
		}
		g.recMu.Unlock()
		if m := g.mapped.Add(int64(n)); m > g.peak.Load() {
			g.raisePeak(m)
		}
		k += n
	}
}

// Discard gives back the RAM in the n bytes at addr, which the guest has
// reported free: whole chunks are unmapped and decommitted, and the
// partial chunks at either end are discarded. It reports false if the
// range is not all RAM.
func (g *guestMemory) Discard(addr, n uint64) bool {
	if !g.Contains(addr, n) {
		return false
	}
	for end := addr + n; addr < end; {
		i := g.chunk(addr)
		start := g.chunkAddr(i)
		stop := min(end, start+ChunkSize)
		if addr == start && stop == start+ChunkSize {
			if g.chunks[i].CompareAndSwap(chunkMapped, chunkBusy) {
				if g.backing.unmapChunk(start) != nil {
					g.chunks[i].Store(chunkMapped)
				} else {
					g.chunks[i].Store(chunkUnmapped)
					g.unmaps.Add(1)
					g.mapped.Add(-1)
				}
			}
		} else if g.chunks[i].Load() == chunkMapped && g.backing.discard(addr, stop-addr) == nil {
			g.discards.Add(1)
			g.discarded.Add(stop - addr)
		}
		addr = stop
	}
	return true
}

// Committed reports how much guest RAM is committed and mapped now, and
// the most there has been.
func (g *guestMemory) Committed() (now, peak uint64) {
	return uint64(g.mapped.Load()) * ChunkSize, uint64(g.peak.Load()) * ChunkSize
}

// stats summarizes the memory's life for the VMM's statistics.
func (g *guestMemory) stats() string {
	now, peak := g.Committed()
	return fmt.Sprintf("memory: %d MiB, committed peak %d MiB, now %d MiB; %d faults, %d chunks prefaulted, %d chunks mapped, %d given back (%d MiB), %d partial chunks discarded (%d KiB)",
		(g.low+g.high)>>20, peak>>20, now>>20, g.faults.Load(), g.prefaulted.Load(), g.maps.Load(), g.unmaps.Load(), g.unmaps.Load()*ChunkSize>>20,
		g.discards.Load(), g.discarded.Load()>>10)
}
