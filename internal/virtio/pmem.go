package virtio

import (
	"fmt"
	"sync/atomic"
)

// Pmem is a virtio-pmem device (virtio 1.2, 5.19): a region of guest
// physical addresses that the host maps memory into, which the guest's
// driver gives the kernel as persistent memory, a disk that a file system
// can read in place (DAX), with no copy in the guest's page cache. The
// region is the host's to map; the device only says where it is. Its one
// queue takes the driver's FLUSH requests, which have nothing to do for
// memory that the guest cannot write.
type Pmem struct {
	// Start and Size are the region's guest physical address and size.
	Start, Size uint64

	// Flushes counts the driver's flushes, and Errors the requests the
	// device refused as wrong.
	Flushes, Errors atomic.Uint64
}

const pmemReqFlush = 0 // VIRTIO_PMEM_REQ_TYPE_FLUSH

func (p *Pmem) DeviceID() uint32 { return 27 }
func (p *Pmem) Features() uint64 { return FeatVersion1 }
func (p *Pmem) NumQueues() int   { return 1 }
func (p *Pmem) Reset()           {}

// Config is struct virtio_pmem_config: start and size.
func (p *Pmem) Config() []byte {
	c := make([]byte, 16)
	le.PutUint64(c[0:], p.Start)
	le.PutUint64(c[8:], p.Size)
	return c
}

// Notify answers the driver's requests: a FLUSH with 0, its success.
func (p *Pmem) Notify(t *Transport, q int) {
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
		if err != nil || len(req) < 4 || len(resp) < 4 || le.Uint32(req) != pmemReqFlush {
			p.Errors.Add(1)
			if len(resp) >= 4 {
				le.PutUint32(resp, 1) // an error
				qu.Push(mem, c.Head, 4)
			} else {
				qu.Push(mem, c.Head, 0)
			}
			continue
		}
		le.PutUint32(resp, 0)
		p.Flushes.Add(1)
		qu.Push(mem, c.Head, 4)
	}
	if served {
		t.Interrupt(q)
	}
}

// Stats summarizes the device's work for the VMM's statistics.
func (p *Pmem) Stats() string {
	return fmt.Sprintf("pmem: %d MiB at %#x, %d flushes, %d bad requests", p.Size>>20, p.Start, p.Flushes.Load(), p.Errors.Load())
}
