package virtio

import (
	"testing"
)

// The tests' region: 16 blocks of 4 KiB past the test memory, which the
// device never reads or writes, only gives back.
const (
	testMemRegion = 0x200000
	testMemBlock  = 0x1000
	testMemSize   = 16 * testMemBlock
)

func newMemDriver(t *testing.T) (*driver, *Mem, *reportMem) {
	m := NewMem(testMemRegion, testMemSize, testMemBlock)
	var rm *reportMem
	d := newDriverWrapped(t, m, func(tm testMem) Memory { rm = &reportMem{testMem: tm}; return rm })
	return d, m, rm
}

// request sends one request and returns the response's type and state.
func (d *driver) memRequest(typ uint16, addr uint64, n uint16) (resp, state uint16) {
	d.t.Helper()
	req, rsp := d.alloc(memReqLen), d.alloc(memRespLen)
	clear(d.mem[req : req+memReqLen])
	le.PutUint16(d.mem[req:], typ)
	le.PutUint64(d.mem[req+8:], addr)
	le.PutUint16(d.mem[req+16:], n)
	for i := range uint64(memRespLen) {
		d.mem[rsp+i] = 0xff
	}
	head := d.add(0, buf{req, memReqLen, false}, buf{rsp, memRespLen, true})
	d.kick(0)
	u := d.collect(0)
	if len(u) != 1 || u[0] != (usedElem{head, memRespLen}) {
		d.t.Fatalf("used %+v", u)
	}
	return le.Uint16(d.mem[rsp:]), le.Uint16(d.mem[rsp+8:])
}

func TestMemConfig(t *testing.T) {
	d, m, _ := newMemDriver(t)
	if m.DeviceID() != 24 || m.NumQueues() != 1 || m.Features() != FeatVersion1|memFeatUnpluggedInaccessible {
		t.Errorf("device %d, %d queues, features %#x", m.DeviceID(), m.NumQueues(), m.Features())
	}
	cfg := func(off uint64) uint64 { return d.pci.Read(barDevice+off, 8) }
	if cfg(0) != testMemBlock || cfg(16) != testMemRegion || cfg(24) != testMemSize || cfg(32) != testMemSize || cfg(40) != 0 || cfg(48) != 0 {
		t.Errorf("config: block %#x, addr %#x, region %#x, usable %#x, plugged %#x, requested %#x",
			cfg(0), cfg(16), cfg(24), cfg(32), cfg(40), cfg(48))
	}
	// A requested size is rounded down to a block, and to the region.
	if got := m.SetRequested(3*testMemBlock + 5); got != 3*testMemBlock || cfg(48) != 3*testMemBlock {
		t.Errorf("requested %#x, config %#x", got, cfg(48))
	}
	if got := m.SetRequested(1 << 40); got != testMemSize {
		t.Errorf("requested %#x past the region", got)
	}
}

// A change to the requested size moves the configuration's generation on
// and interrupts the driver on its configuration vector, once it is set up.
func TestMemConfigChanged(t *testing.T) {
	d, m, _ := newMemDriver(t)
	d.pci.Write(commonConfigVector, 2, 0)
	gen := d.pci.Read(commonConfigGen, 1)
	before := d.interrupts()
	m.SetRequested(2 * testMemBlock)
	if d.pci.Read(commonConfigGen, 1) == gen {
		t.Error("the generation did not move")
	}
	if d.interrupts() != before+1 {
		t.Errorf("%d interrupts for a change", d.interrupts()-before)
	}
	m.SetRequested(2 * testMemBlock)
	if d.interrupts() != before+1 {
		t.Error("the same size again interrupted")
	}
	// Reset: no interrupt until the driver has set the device up again.
	d.pci.Write(commonStatus, 1, 0)
	m.SetRequested(4 * testMemBlock)
	if d.interrupts() != before+1 {
		t.Error("interrupted a device that was reset")
	}
}

func TestMemRequests(t *testing.T) {
	d, m, rm := newMemDriver(t)
	var changes []uint64
	m.OnChange = func(p uint64) { changes = append(changes, p) }
	blk := func(i uint64) uint64 { return testMemRegion + i*testMemBlock }

	// Nothing requested: a plug is refused, not wrong.
	if r, _ := d.memRequest(memReqPlug, blk(0), 2); r != memRespNack {
		t.Errorf("plug with nothing requested: %d", r)
	}
	m.SetRequested(4 * testMemBlock)
	if r, _ := d.memRequest(memReqPlug, blk(0), 2); r != memRespAck {
		t.Errorf("plug: %d", r)
	}
	if r, _ := d.memRequest(memReqPlug, blk(4), 3); r != memRespNack {
		t.Errorf("plug past the requested size: %d", r)
	}
	if r, _ := d.memRequest(memReqPlug, blk(1), 2); r != memRespError {
		t.Errorf("plug of a plugged block: %d", r)
	}
	if r, _ := d.memRequest(memReqPlug, blk(4), 2); r != memRespAck {
		t.Errorf("second plug: %d", r)
	}
	if got := d.pci.Read(barDevice+40, 8); got != 4*testMemBlock || m.Plugged.Load() != 4*testMemBlock {
		t.Errorf("plugged size %#x", got)
	}
	for _, c := range []struct {
		addr  uint64
		n     uint16
		state uint16
	}{{blk(0), 2, memStatePlugged}, {blk(2), 2, memStateUnplugged}, {blk(1), 4, memStateMixed}} {
		if r, s := d.memRequest(memReqState, c.addr, c.n); r != memRespAck || s != c.state {
			t.Errorf("state of %d blocks at %#x: %d %d, want %d", c.n, c.addr, r, s, c.state)
		}
	}
	// Wrong requests: unaligned, outside the region, empty, unknown.
	for _, c := range []struct {
		typ  uint16
		addr uint64
		n    uint16
	}{
		{memReqState, blk(0) + 1, 1}, {memReqState, testMemRegion - testMemBlock, 1}, {memReqState, blk(15), 2},
		{memReqPlug, blk(0), 0}, {memReqUnplug, blk(3), 2}, {9, blk(0), 1},
	} {
		if r, _ := d.memRequest(c.typ, c.addr, c.n); r != memRespError {
			t.Errorf("request %d for %d blocks at %#x: %d", c.typ, c.n, c.addr, r)
		}
	}

	// Unplugging gives the blocks back to the host.
	rm.discarded = nil
	if r, _ := d.memRequest(memReqUnplug, blk(4), 2); r != memRespAck {
		t.Errorf("unplug: %d", r)
	}
	if len(rm.discarded) != 2 || rm.discarded[0] != [2]uint64{blk(4), testMemBlock} || rm.discarded[1] != [2]uint64{blk(5), testMemBlock} {
		t.Errorf("discarded %x", rm.discarded)
	}
	if r, _ := d.memRequest(memReqUnplugAll, 0, 0); r != memRespAck || m.Plugged.Load() != 0 || len(rm.discarded) != 4 {
		t.Errorf("unplug all: %d, %#x plugged, %d discarded", r, m.Plugged.Load(), len(rm.discarded))
	}
	want := []uint64{2 * testMemBlock, 4 * testMemBlock, 2 * testMemBlock, 0}
	if len(changes) != len(want) {
		t.Fatalf("changes %x, want %x", changes, want)
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Errorf("changes %x, want %x", changes, want)
		}
	}
	if m.Errors.Load() != 7 || m.Plugs.Load() != 4 || m.Unplugs.Load() != 4 {
		t.Errorf("%d errors, %d plugs, %d unplugs", m.Errors.Load(), m.Plugs.Load(), m.Unplugs.Load())
	}
}

// A chain without room for the response is returned unanswered.
func TestMemBadChain(t *testing.T) {
	d, m, _ := newMemDriver(t)
	req := d.alloc(memReqLen)
	head := d.add(0, buf{req, memReqLen, false})
	d.kick(0)
	if u := d.collect(0); len(u) != 1 || u[0] != (usedElem{head, 0}) || m.Errors.Load() != 1 {
		t.Errorf("used %+v, %d errors", u, m.Errors.Load())
	}
}
