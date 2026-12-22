package virtio

import "testing"

func TestPmemConfig(t *testing.T) {
	p := &Pmem{Start: 1 << 40, Size: 24 << 20}
	d := newDriver(t, p)
	if p.DeviceID() != 27 || p.NumQueues() != 1 || p.Features() != FeatVersion1 {
		t.Errorf("device %d, %d queues, features %#x", p.DeviceID(), p.NumQueues(), p.Features())
	}
	if start, size := d.pci.Read(barDevice, 8), d.pci.Read(barDevice+8, 8); start != 1<<40 || size != 24<<20 {
		t.Errorf("config: start %#x, size %#x", start, size)
	}
}

// pmemRequest sends one request of n bytes whose first four are typ, with
// a response of rn bytes, and returns the bytes the device wrote and the
// response's status.
func (d *driver) pmemRequest(typ uint32, n, rn uint32) (written uint32, status uint32) {
	d.t.Helper()
	req, rsp := d.alloc(uint64(n)), d.alloc(4)
	if n >= 4 {
		le.PutUint32(d.mem[req:], typ)
	}
	le.PutUint32(d.mem[rsp:], 0xffffffff)
	bufs := []buf{{req, n, false}}
	if rn > 0 {
		bufs = append(bufs, buf{rsp, rn, true})
	}
	head := d.add(0, bufs...)
	d.kick(0)
	u := d.collect(0)
	if len(u) != 1 || u[0].head != head {
		d.t.Fatalf("used %+v", u)
	}
	return u[0].len, le.Uint32(d.mem[rsp:])
}

// A flush succeeds: the region is the host's files, which the guest never
// writes. A request of another type, or one without room for its answer,
// is refused.
func TestPmemFlush(t *testing.T) {
	p := &Pmem{Start: 1 << 40, Size: 2 << 20}
	d := newDriver(t, p)
	before := d.interrupts()
	if n, status := d.pmemRequest(pmemReqFlush, 4, 4); n != 4 || status != 0 {
		t.Errorf("flush: %d bytes, status %d", n, status)
	}
	if d.interrupts() != before+1 {
		t.Errorf("%d interrupts for a flush", d.interrupts()-before)
	}
	if n, status := d.pmemRequest(7, 4, 4); n != 4 || status != 1 {
		t.Errorf("unknown request: %d bytes, status %d", n, status)
	}
	if n, _ := d.pmemRequest(pmemReqFlush, 4, 0); n != 0 {
		t.Errorf("no response buffer: %d bytes", n)
	}
	if n, status := d.pmemRequest(pmemReqFlush, 2, 4); n != 4 || status != 1 {
		t.Errorf("short request: %d bytes, status %d", n, status)
	}
	if p.Flushes.Load() != 1 || p.Errors.Load() != 3 {
		t.Errorf("%d flushes, %d errors", p.Flushes.Load(), p.Errors.Load())
	}
}
