package virtio

import (
	"sync"
	"sync/atomic"
)

// msix is a function's MSI-X table: for each vector, the message that
// interrupts the guest, which its kernel writes, and changes as it moves the
// interrupt to another CPU. A vector raised while it is masked stays pending
// until it is not.
//
// Each vector has a lock of its own, held while its message is sent, so that
// no interrupt goes by an address and data of which the guest has written
// one.
type msix struct {
	deliver func(addr uint64, data uint32)
	sent    atomic.Uint64
	state   atomic.Uint32 // msixOn, msixMasked
	vectors []msixVector
}

type msixVector struct {
	mu      sync.Mutex
	addr    uint64
	data    uint32
	masked  bool
	pending bool
}

const (
	msixOn     = 1
	msixMasked = 2

	msixEntrySize = 16
)

func newMSIX(n int, deliver func(addr uint64, data uint32)) *msix {
	m := &msix{deliver: deliver, vectors: make([]msixVector, n)}
	for i := range m.vectors {
		m.vectors[i].masked = true
	}
	return m
}

func (m *msix) size() int { return len(m.vectors) }

// control is the capability's message control: whether MSI-X is enabled, and
// the whole function masked.
func (m *msix) control(on, masked bool) {
	var s uint32
	if on {
		s |= msixOn
	}
	if masked {
		s |= msixMasked
	}
	if m.state.Swap(s) != s {
		for i := range m.vectors {
			v := &m.vectors[i]
			v.mu.Lock()
			m.flush(v)
			v.mu.Unlock()
		}
	}
}

// raise interrupts the guest through vector i, if the driver has given it
// one.
func (m *msix) raise(i uint16) {
	if int(i) >= len(m.vectors) {
		return
	}
	v := &m.vectors[i]
	v.mu.Lock()
	v.pending = true
	m.flush(v)
	v.mu.Unlock()
}

// flush sends v's message if it is pending and may go. v.mu is held.
func (m *msix) flush(v *msixVector) {
	if v.pending && !v.masked && m.state.Load() == msixOn {
		v.pending = false
		m.sent.Add(1)
		m.deliver(v.addr, v.data)
	}
}

// readPending serves a read of size bytes at off in the pending bits.
func (m *msix) readPending(off uint64, size int) (val uint64) {
	for i := range m.vectors {
		if at := uint64(i) / 8; at >= off && at < off+uint64(size) {
			v := &m.vectors[i]
			v.mu.Lock()
			if v.pending {
				val |= 1 << (uint64(i) - 8*off)
			}
			v.mu.Unlock()
		}
	}
	return val
}

// read and write serve accesses to the table, which the guest makes 4 or 8
// bytes at a time.
func (m *msix) read(off uint64, size int) uint64 {
	if off%4 != 0 || off/msixEntrySize >= uint64(len(m.vectors)) {
		return 0
	}
	v := &m.vectors[off/msixEntrySize]
	v.mu.Lock()
	defer v.mu.Unlock()
	word := func(i uint64) uint64 {
		switch i {
		case 0:
			return v.addr & 0xffffffff
		case 1:
			return v.addr >> 32
		case 2:
			return uint64(v.data)
		}
		if v.masked {
			return 1
		}
		return 0
	}
	i := off % msixEntrySize / 4
	val := word(i)
	if size == 8 && i%2 == 0 {
		val |= word(i+1) << 32
	}
	return val
}

func (m *msix) write(off uint64, size int, val uint64) {
	if off%4 != 0 || size < 4 || off/msixEntrySize >= uint64(len(m.vectors)) {
		return
	}
	v := &m.vectors[off/msixEntrySize]
	v.mu.Lock()
	defer v.mu.Unlock()
	set := func(i uint64, w uint32) {
		switch i {
		case 0:
			v.addr = v.addr&^0xffffffff | uint64(w)
		case 1:
			v.addr = v.addr&0xffffffff | uint64(w)<<32
		case 2:
			v.data = w
		case 3:
			v.masked = w&1 != 0
		}
	}
	i := off % msixEntrySize / 4
	set(i, uint32(val))
	if size == 8 && i%2 == 0 {
		set(i+1, uint32(val>>32))
	}
	m.flush(v)
}
