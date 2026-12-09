package virtio

import (
	"fmt"
	"sync/atomic"
)

// Mem is a virtio-mem device (virtio 1.2, 5.15): a region of guest
// physical addresses past the RAM the guest boots with, into which the
// host asks the guest's driver to plug memory, a block at a time, or from
// which it asks it to unplug it, by setting the size it requests. The
// driver plugs and unplugs blocks with requests on the device's one queue.
//
// Plugging commits nothing: the guest's first touch of a block maps it, as
// for any RAM. Unplugging gives each block back to the host through guest
// memory's Discarder, as the balloon gives back what the guest reports
// free. The whole region is usable from the start, so the host never has
// to shrink it; the size it requests is what bounds the guest's memory.
//
// Its state is guarded by the transport's lock: the driver's requests
// hold it, and the host changes the requested size through Do.
type Mem struct {
	addr, size, block uint64

	t         *Transport
	requested uint64
	plugged   []uint64 // a bit for each block
	nPlugged  uint64   // in blocks

	// Plugged and Requested mirror the device's sizes, in bytes, for
	// readers without the lock; Plugs and Unplugs count the blocks the
	// driver plugged and unplugged, and Errors the requests the device
	// refused as wrong.
	Plugged, Requested, Plugs, Unplugs, Errors atomic.Uint64

	// OnChange, if set before the device is used, is called with the
	// transport's lock held each time the plugged size changes.
	OnChange func(plugged uint64)
}

// Feature bits and the request and response types of virtio-mem.
const (
	memFeatUnpluggedInaccessible = 1 << 1

	memReqPlug      = 0
	memReqUnplug    = 1
	memReqUnplugAll = 2
	memReqState     = 3

	memRespAck   = 0
	memRespNack  = 1
	memRespBusy  = 2
	memRespError = 3

	memStatePlugged   = 0
	memStateUnplugged = 1
	memStateMixed     = 2

	memReqLen  = 24 // struct virtio_mem_req
	memRespLen = 10 // struct virtio_mem_resp
)

// NewMem makes a device for the region of size bytes at addr, in blocks
// of block bytes, a power of two that divides both.
func NewMem(addr, size, block uint64) *Mem {
	n := size / block
	return &Mem{addr: addr, size: size, block: block, plugged: make([]uint64, (n+63)/64)}
}

func (m *Mem) DeviceID() uint32 { return 24 }

// Features offers VIRTIO_MEM_F_UNPLUGGED_INACCESSIBLE: the guest does not
// read unplugged memory, which the host has given back.
func (m *Mem) Features() uint64 { return FeatVersion1 | memFeatUnpluggedInaccessible }
func (m *Mem) NumQueues() int   { return 1 }

// Reset keeps what is plugged, as the device must: a driver that finds
// memory plugged as it starts unplugs it all first.
func (m *Mem) Reset() {}

func (m *Mem) Attach(t *Transport) { m.t = t }

// RegionSize is the size of the device's region.
func (m *Mem) RegionSize() uint64 { return m.size }

// Driven reports whether the guest's driver has ever set the device up.
func (m *Mem) Driven() bool { return m.t != nil && m.t.Driven() }

// Config is struct virtio_mem_config: block_size, node_id and padding,
// addr, region_size, usable_region_size, plugged_size and requested_size.
func (m *Mem) Config() []byte {
	c := make([]byte, 56)
	le.PutUint64(c[0:], m.block)
	le.PutUint64(c[16:], m.addr)
	le.PutUint64(c[24:], m.size)
	le.PutUint64(c[32:], m.size)
	le.PutUint64(c[40:], m.nPlugged*m.block)
	le.PutUint64(c[48:], m.requested)
	return c
}

// SetRequested asks the guest to have n bytes plugged, rounded down to a
// block and at most the region, and returns the size requested. It does
// nothing once the transport is closed.
func (m *Mem) SetRequested(n uint64) uint64 {
	n = min(n, m.size) &^ (m.block - 1)
	if m.t == nil {
		return 0
	}
	m.t.Do(func() {
		if n == m.requested {
			return
		}
		m.requested = n
		m.Requested.Store(n)
		m.t.ConfigChanged()
	})
	return n
}

// Notify serves the driver's requests, on the vCPU that kicked.
func (m *Mem) Notify(t *Transport, q int) {
	qu := t.Queue(q)
	if qu == nil {
		return
	}
	mem := t.Memory()
	served := false
	for {
		c, ok, err := qu.Pop(mem)
		if !ok {
			break
		}
		served = true
		var req, resp []byte
		for _, b := range c.Buffers {
			switch {
			case !b.Writable && req == nil:
				req = b.Data
			case b.Writable && resp == nil:
				resp = b.Data
			}
		}
		if err != nil || len(req) < memReqLen || len(resp) < memRespLen {
			m.Errors.Add(1)
			qu.Push(mem, c.Head, 0)
			continue
		}
		typ, state := m.serve(t, le.Uint16(req[0:]), le.Uint64(req[8:]), uint64(le.Uint16(req[16:])))
		clear(resp[:memRespLen])
		le.PutUint16(resp[0:], typ)
		le.PutUint16(resp[8:], state)
		qu.Push(mem, c.Head, memRespLen)
	}
	if served {
		t.Interrupt(q)
	}
}

// serve answers one request for the n blocks at addr.
func (m *Mem) serve(t *Transport, typ uint16, addr, n uint64) (resp, state uint16) {
	switch typ {
	case memReqUnplugAll:
		m.unplug(t, 0, m.size/m.block)
		return memRespAck, 0
	case memReqPlug, memReqUnplug, memReqState:
	default:
		m.Errors.Add(1)
		return memRespError, 0
	}
	first, ok := m.blocks(addr, n)
	if !ok {
		m.Errors.Add(1)
		return memRespError, 0
	}
	plugged := m.count(first, n)
	switch typ {
	case memReqState:
		switch plugged {
		case n:
			return memRespAck, memStatePlugged
		case 0:
			return memRespAck, memStateUnplugged
		}
		return memRespAck, memStateMixed
	case memReqPlug:
		if plugged != 0 {
			m.Errors.Add(1)
			return memRespError, 0
		}
		if (m.nPlugged+n)*m.block > m.requested {
			return memRespNack, 0
		}
		for i := first; i < first+n; i++ {
			m.plugged[i/64] |= 1 << (i % 64)
		}
		m.nPlugged += n
		m.Plugs.Add(n)
		m.changed()
		return memRespAck, 0
	default: // memReqUnplug
		if plugged != n {
			m.Errors.Add(1)
			return memRespError, 0
		}
		m.unplug(t, first, n)
		return memRespAck, 0
	}
}

// blocks returns the index of the first of the n blocks at addr, if they
// are all in the region.
func (m *Mem) blocks(addr, n uint64) (first uint64, ok bool) {
	if n == 0 || addr < m.addr || addr&(m.block-1) != 0 {
		return 0, false
	}
	first = (addr - m.addr) / m.block
	if first >= m.size/m.block || n > m.size/m.block-first {
		return 0, false
	}
	return first, true
}

// count is how many of the n blocks from first are plugged.
func (m *Mem) count(first, n uint64) (plugged uint64) {
	for i := first; i < first+n; i++ {
		plugged += m.plugged[i/64] >> (i % 64) & 1
	}
	return plugged
}

// unplug unplugs the plugged blocks of the n from first and gives them
// back to the host.
func (m *Mem) unplug(t *Transport, first, n uint64) {
	d, _ := t.Memory().(Discarder)
	gone := uint64(0)
	for i := first; i < first+n; i++ {
		if m.plugged[i/64]>>(i%64)&1 == 0 {
			continue
		}
		m.plugged[i/64] &^= 1 << (i % 64)
		gone++
		if d != nil {
			d.Discard(m.addr+i*m.block, m.block)
		}
	}
	if gone > 0 {
		m.nPlugged -= gone
		m.Unplugs.Add(gone)
		m.changed()
	}
}

func (m *Mem) changed() {
	m.Plugged.Store(m.nPlugged * m.block)
	if m.OnChange != nil {
		m.OnChange(m.nPlugged * m.block)
	}
}

// Stats summarizes the device's work for the VMM's statistics.
func (m *Mem) Stats() string {
	return fmt.Sprintf("virtio-mem: %d MiB plugged of %d requested; %d blocks plugged, %d unplugged, %d bad requests",
		m.Plugged.Load()>>20, m.Requested.Load()>>20, m.Plugs.Load(), m.Unplugs.Load(), m.Errors.Load())
}
