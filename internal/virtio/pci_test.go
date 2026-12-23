package virtio

import (
	"fmt"
	"slices"
	"sync"
	"testing"
)

// message is one MSI message.
type message struct {
	addr uint64
	data uint32
}

// testFunction makes dev a PCI function, and returns what collects the
// messages it has sent since the last call.
func testFunction(t *testing.T, dev Device) (*PCI, func() []message) {
	var mu sync.Mutex
	var sent []message
	p := NewPCI(dev, make(testMem, 1<<16), PCIOptions{BAR: testBAR, Config: make([]byte, PCIConfigSize), Logf: t.Logf,
		Deliver: func(addr uint64, data uint32) {
			mu.Lock()
			sent = append(sent, message{addr, data})
			mu.Unlock()
		}})
	return p, func() []message {
		mu.Lock()
		defer mu.Unlock()
		out := sent
		sent = nil
		return out
	}
}

// TestPCICapabilities walks the capabilities as Linux does, and checks that
// each structure lies in BAR 0, apart from the others.
func TestPCICapabilities(t *testing.T) {
	p, _ := testFunction(t, &Console{Ports: []Port{{Name: "a"}}})
	if p.ConfigRead(pciStatus, 2)&pciStatusCaps == 0 {
		t.Fatal("no capabilities")
	}
	type region struct {
		what     string
		off, len uint32
	}
	var regions []region
	var kinds []uint32
	for at := int(p.ConfigRead(pciCapPointer, 1)); at != 0; at = int(p.ConfigRead(at+1, 1)) {
		switch id := p.ConfigRead(at, 1); id {
		case pciCapMSIX:
			n := p.ConfigRead(at+2, 2)&0x7ff + 1
			if n != 2 {
				t.Errorf("%d vectors, want 2", n)
			}
			regions = append(regions, region{"table", p.ConfigRead(at+4, 4), n * msixEntrySize}, region{"pending", p.ConfigRead(at+8, 4), 8})
		case pciCapVendor:
			if bar := p.ConfigRead(at+4, 1); bar != 0 {
				t.Errorf("structure in BAR %d", bar)
			}
			kinds = append(kinds, p.ConfigRead(at+3, 1))
			regions = append(regions, region{fmt.Sprint("structure ", kinds[len(kinds)-1]), p.ConfigRead(at+8, 4), p.ConfigRead(at+12, 4)})
		default:
			t.Errorf("capability %#x", id)
		}
	}
	if !slices.Equal(kinds, []uint32{capCommon, capNotify, capISR, capDevice}) {
		t.Errorf("virtio structures %v", kinds)
	}
	slices.SortFunc(regions, func(a, b region) int { return int(a.off) - int(b.off) })
	for i, r := range regions {
		if r.len == 0 || r.off+r.len > PCIWindowSize || i > 0 && regions[i-1].off+regions[i-1].len > r.off {
			t.Errorf("regions overlap or do not fit: %+v", regions)
		}
	}
	if pin := p.ConfigRead(0x3d, 1); pin != 0 {
		t.Errorf("interrupt pin %d: there is no INTx", pin)
	}
}

// Configuration space takes only the bits it has, at any width.
func TestPCIConfigWrites(t *testing.T) {
	p, _ := testFunction(t, &Blk{})
	before := make([]uint32, 0x100/4)
	for i := range before {
		before[i] = p.ConfigRead(4*i, 4)
	}
	for _, size := range []int{1, 2, 4} {
		for off := 0; off < 0x100; off += size {
			if at := off &^ 3; at != pciCommand && at != cfgMSIX && at != pciBAR0 && at != pciInterruptLine {
				p.ConfigWrite(off, size, 0xffffffff)
			}
		}
	}
	for i, was := range before {
		if now := p.ConfigRead(4*i, 4); now != was {
			t.Errorf("configuration word %#x went from %#x to %#x", 4*i, was, now)
		}
	}
	p.ConfigWrite(pciCommand, 2, 0xffff)
	if got := p.ConfigRead(pciCommand, 2); got != pciCommandMask {
		t.Errorf("command register reads %#x, want %#x", got, pciCommandMask)
	}
	p.ConfigWrite(cfgMSIX+2, 2, 0xffff)
	if got := p.ConfigRead(cfgMSIX+2, 2); got != msixEnable|msixMask|1 {
		t.Errorf("MSI-X control reads %#x", got)
	}
	p.ConfigRead(PCIConfigSize-1, 4)
	p.ConfigWrite(PCIConfigSize-1, 4, 1)
}

// setVector writes vector v's message to the table, as Linux does, leaving
// it masked or not.
func setVector(p *PCI, v uint64, m message, mask uint64) {
	at := barTable + v*msixEntrySize
	p.Write(at+12, 4, 1)
	p.Write(at, 4, m.addr&0xffffffff)
	p.Write(at+4, 4, m.addr>>32)
	p.Write(at+8, 4, uint64(m.data))
	p.Write(at+12, 4, mask)
}

func TestMSIX(t *testing.T) {
	p, sent := testFunction(t, &Blk{})
	want := func(what string, w ...message) {
		t.Helper()
		if got := sent(); !slices.Equal(got, w) {
			t.Errorf("%s: sent %v, want %v", what, got, w)
		}
	}
	pending := func() uint64 { return p.Read(barPending, 8) }
	a, b := message{0xfee01000, 0x41}, message{0xfee02004, 0x52}

	p.msix.raise(1)
	want("disabled")
	setVector(p, 1, a, 0)
	want("still disabled")
	if pending() != 2 {
		t.Errorf("pending bits %#x, want 2", pending())
	}
	p.ConfigWrite(cfgMSIX+2, 2, msixEnable|msixMask)
	want("function masked")
	p.ConfigWrite(cfgMSIX+2, 2, msixEnable)
	want("function unmasked", a)
	if pending() != 0 {
		t.Errorf("pending bits %#x, want none", pending())
	}
	p.msix.raise(1)
	p.msix.raise(1)
	want("raised twice", a, a)

	p.msix.raise(0)
	want("vector 0, masked from the start")
	setVector(p, 0, b, 0)
	want("vector 0 unmasked", b)

	p.Write(barTable+msixEntrySize+12, 4, 1)
	p.msix.raise(1)
	p.msix.raise(1)
	want("vector masked")
	setVector(p, 1, b, 0)
	want("moved while pending", b)

	p.msix.raise(noVector) // a queue that was given none
	p.msix.raise(2)
	want("no such vector")

	// 8-byte accesses, and what reads back.
	p.Write(barTable, 8, a.addr)
	p.Write(barTable+8, 8, uint64(a.data)|1<<32)
	if got := p.Read(barTable, 8); got != a.addr {
		t.Errorf("address reads %#x", got)
	}
	if got := p.Read(barTable+8, 8); got != uint64(a.data)|1<<32 {
		t.Errorf("data and control read %#x", got)
	}
	p.Write(barTable+5*msixEntrySize, 4, 1) // past the table
	if got := p.Read(barTable+5*msixEntrySize, 4); got != 0 {
		t.Errorf("past the table reads %#x", got)
	}
}

// A vector moves from one CPU to another while it is raised: every message
// goes out whole, and the last raise is not lost.
func TestMSIXMove(t *testing.T) {
	p, sent := testFunction(t, &Blk{})
	p.ConfigWrite(cfgMSIX+2, 2, msixEnable)
	cpu := func(i int) message { return message{0xfee00000 + uint64(i&3)<<12, uint32(0x40 + i&3)} }
	setVector(p, 1, cpu(0), 0)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				p.msix.raise(1)
			}
		}()
	}
	for i := range 2000 {
		setVector(p, 1, cpu(i), 0)
	}
	wg.Wait()
	for _, m := range sent() {
		if !slices.Contains([]message{cpu(0), cpu(1), cpu(2), cpu(3)}, m) {
			t.Fatalf("torn message %+v", m)
		}
	}
	p.Write(barTable+msixEntrySize+12, 4, 1)
	p.msix.raise(1)
	setVector(p, 1, cpu(1), 0)
	if got := sent(); len(got) != 1 || got[0] != cpu(1) {
		t.Errorf("raised while it moved: sent %v", got)
	}
}

// A queue interrupts through the vector it was given, and none after a reset.
func TestQueueVector(t *testing.T) {
	p, sent := testFunction(t, &Blk{})
	p.ConfigWrite(cfgMSIX+2, 2, msixEnable)
	m := message{0xfee00000, 0x60}
	setVector(p, 1, m, 0)
	p.raise(0)
	if got := sent(); len(got) != 0 {
		t.Errorf("a queue without a vector sent %v", got)
	}
	if got := p.Read(commonQueueVector, 2); got != noVector {
		t.Errorf("vector reads %#x before it is set", got)
	}
	p.Write(commonQueueVector, 2, 2)
	if got := p.Read(commonQueueVector, 2); got != noVector {
		t.Errorf("a vector past the table was taken: %#x", got)
	}
	p.Write(commonQueueVector, 2, 1)
	p.raise(0)
	if got := sent(); !slices.Equal(got, []message{m}) {
		t.Errorf("sent %v, want %v", got, m)
	}
	p.Write(commonConfigVector, 2, 0)
	p.Write(commonStatus, 1, 0)
	if q, c := p.Read(commonQueueVector, 2), p.Read(commonConfigVector, 2); q != noVector || c != noVector {
		t.Errorf("vectors %#x and %#x after a reset", q, c)
	}
	// A queue that does not exist.
	p.Write(commonQueueSel, 2, 9)
	p.Write(commonQueueVector, 2, 1)
	p.Write(commonQueueEnable, 2, 1)
	if got := p.Read(commonQueueSize, 2); got != 0 {
		t.Errorf("queue 9 has size %d", got)
	}
	p.Write(barNotify+4*9, 2, 9)
}

// A configuration change moves the generation on, and interrupts the driver
// on its configuration vector only once it has set the device up.
func TestConfigChanged(t *testing.T) {
	p, sent := testFunction(t, &Blk{})
	p.ConfigWrite(cfgMSIX+2, 2, msixEnable)
	m := message{0xfee00000, 0x61}
	setVector(p, 0, m, 0)
	p.Write(commonConfigVector, 2, 0)
	gen := func() uint64 { return p.Read(commonConfigGen, 1) }
	change := func() { p.t.Do(p.t.ConfigChanged) }

	g := gen()
	change()
	if gen() == g {
		t.Error("the generation did not move")
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("interrupted before DRIVER_OK: %v", got)
	}
	p.Write(commonStatus, 1, statusDriverOK)
	g = gen()
	change()
	if gen() == g {
		t.Error("the generation did not move once driven")
	}
	if got := sent(); !slices.Equal(got, []message{m}) {
		t.Errorf("sent %v, want %v", got, m)
	}
	// Without a configuration vector, nothing is sent.
	p.Write(commonConfigVector, 2, noVector)
	change()
	if got := sent(); len(got) != 0 {
		t.Errorf("sent %v without a vector", got)
	}
}

// TestPCITableBAR checks the function FreeBSD's driver gets, whose MSI-X
// table is a BAR of its own, and that neither BAR moves.
func TestPCITableBAR(t *testing.T) {
	const at = 0xd0004000
	p := NewPCI(&Blk{}, nil, PCIOptions{BAR: at, TableBAR: true, Config: make([]byte, PCIConfigSize), Deliver: func(uint64, uint32) {},
		Move: func(from, to uint32) bool { t.Errorf("asked to move from %#x to %#x", from, to); return true }, Logf: t.Logf})
	if b0, b1 := p.ConfigRead(pciBAR0, 4), p.ConfigRead(pciBAR1, 4); b0 != at || b1 != at+PCIWindowSize/2 {
		t.Errorf("the BARs are at %#x and %#x", b0, b1)
	}
	table, pending := p.ConfigRead(cfgMSIX+4, 4), p.ConfigRead(cfgMSIX+8, 4)
	if table&7 != 1 || pending&7 != 1 || table&^7+PCIWindowSize/2 != barTable || pending&^7+PCIWindowSize/2 != barPending {
		t.Errorf("the MSI-X table is at %#x and its pending bits at %#x", table, pending)
	}
	for off := pciBAR0; off <= pciBAR1; off += 4 {
		was := p.ConfigRead(off, 4)
		p.ConfigWrite(off, 4, 0xffffffff)
		if got := p.ConfigRead(off, 4); got != 0xffffffff-(PCIWindowSize/2-1) {
			t.Errorf("BAR %d says its size is %#x", (off-pciBAR0)/4, got)
		}
		p.ConfigWrite(off, 4, 0xc0000000)
		if got := p.ConfigRead(off, 4); got != was {
			t.Errorf("BAR %d moved to %#x", (off-pciBAR0)/4, got)
		}
	}
	// The table is in the second half of the function's window.
	p.Write(barTable, 4, 0xfee01000)
	if got := p.Read(barTable, 4); got != 0xfee01000 {
		t.Errorf("the table reads %#x", got)
	}
}

func TestNetMTUFeature(t *testing.T) {
	if (&Net{}).Features()&netFeatMTU != 0 {
		t.Error("a device with no MTU offers one")
	}
	if (&Net{MTU: 1500}).Features()&netFeatMTU == 0 {
		t.Error("a device with an MTU does not offer it")
	}
}
