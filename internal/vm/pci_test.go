package vm

import (
	"fmt"
	"sync"
	"testing"

	"github.com/quasidock/runwhp/internal/virtio"
)

type noMem struct{}

func (noMem) Slice(addr, n uint64) ([]byte, bool) { return nil, false }

// testBus is a bus of n block devices, the last of which are told of the
// deliveries it makes, with configuration space for them alone.
func testBus(t testing.TB, n int) (*pciBus, func() []delivery) {
	t.Helper()
	return testBusSized(t, n, pciConfigBytes(n))
}

// hotBus is a bus of n block devices with all of configuration space, as a
// running guest's has, so that devices can be added.
func hotBus(t testing.TB, n int) *pciBus {
	t.Helper()
	b, _ := testBusSized(t, n, 1<<20)
	return b
}

func testBusSized(t testing.TB, n, config int) (*pciBus, func() []delivery) {
	t.Helper()
	var devices []virtio.Device
	for i := range n {
		devices = append(devices, &virtio.Blk{Serial: fmt.Sprint(i)})
	}
	var mu sync.Mutex
	var got []delivery
	b := newPCIBus(devices, noMem{}, make([]byte, config), false, func(mode, destMode, dest, vector uint32) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, delivery{mode, destMode, dest, vector})
		return nil
	}, t.Logf)
	return b, func() []delivery {
		mu.Lock()
		defer mu.Unlock()
		out := got
		got = nil
		return out
	}
}

// scan finds the functions on the bus as Linux does: function 0 of every
// slot, and the others if its header says there are any.
func scan(b *pciBus) (found []int) {
	for slot := range pciSlots {
		for fn := range pciFunctions {
			at := uint64(slot*pciFunctions+fn) * virtio.PCIConfigSize
			if id := b.configRead(at, 4); id == 0xffffffff || id == 0 {
				if fn == 0 {
					break
				}
				continue
			}
			found = append(found, slot*pciFunctions+fn)
			if fn == 0 && b.configRead(at+0xe, 1)&0x80 == 0 {
				break
			}
		}
	}
	return found
}

func TestPCIScan(t *testing.T) {
	for _, n := range []int{0, 1, 7, 8, 9, 127, pciDevices} {
		b, _ := testBus(t, n)
		found := scan(b)
		if len(found) != 1+n || found[0] != 0 {
			t.Fatalf("%d devices: found functions %v", n, found)
		}
		for i, at := range found[1:] {
			if at != pciFunctions+i {
				t.Fatalf("%d devices: device %d is function %d", n, i, at)
			}
			// What a mapping shows is what a read that exits returns.
			off := uint64(at) * virtio.PCIConfigSize
			if got := uint64(b.config[off]) | uint64(b.config[off+1])<<8; got != b.configRead(off, 2) || got != 0x1af4 {
				t.Fatalf("device %d's vendor is %#x", i, got)
			}
		}
	}
}

// A guest learns a BAR's size by writing ones to it, and cannot move it
// out of the bus's window.
func TestPCIBARSizing(t *testing.T) {
	b, _ := testBus(t, 10)
	for i := range 10 {
		bar := uint64(pciFunctions+i)*virtio.PCIConfigSize + 0x10
		home := b.configRead(bar, 4)
		if f, off := b.window(home); f != b.functions()[i] || off != 0 {
			t.Fatalf("device %d's BAR is at %#x", i, home)
		}
		b.configWrite(bar, 4, 0xffffffff)
		if got := b.configRead(bar, 4); got != 0xffffffff&^(virtio.PCIWindowSize-1) {
			t.Errorf("BAR sizes as %#x", got)
		}
		b.configWrite(bar, 4, 0x12340000)
		if got := b.configRead(bar, 4); got != home {
			t.Errorf("BAR moved from %#x to %#x", home, got)
		}
		for r := uint64(4); r < 24; r += 4 { // no other BAR
			b.configWrite(bar+r, 4, 0xffffffff)
			if got := b.configRead(bar+r, 4); got != 0 {
				t.Errorf("BAR at +%d reads %#x", r, got)
			}
		}
	}
	// The host bridge, and functions that are not there, take no writes.
	for _, at := range []uint64{0, 0x10, uint64(pciFunctions+10) * virtio.PCIConfigSize, 200 * virtio.PCIConfigSize} {
		was := b.configRead(at, 4)
		b.configWrite(at, 4, 0x55aa55aa)
		if got := b.configRead(at, 4); got != was {
			t.Errorf("configuration space at %#x went from %#x to %#x", at, was, got)
		}
	}
}

// A guest may move a BAR to a window no other function has, as Linux does
// for a function it finds as it rescans the bus; its registers are then
// reached there alone.
func TestPCIBARMove(t *testing.T) {
	b, _ := testBus(t, 3)
	f := b.functions()[1]
	bar := uint64(pciFunctions+1)*virtio.PCIConfigSize + 0x10
	home := b.configRead(bar, 4)
	for _, to := range []uint64{pciBARs, pciBARs + 2*virtio.PCIWindowSize, pciBARs + virtio.PCIWindowSize/2, pciECAM, pciBARs - virtio.PCIWindowSize} {
		b.configWrite(bar, 4, to)
		if got := b.configRead(bar, 4); got != home {
			t.Errorf("BAR moved from %#x to %#x, onto another function's or outside", home, got)
		}
	}
	to := uint64(pciBARs + 40*virtio.PCIWindowSize)
	b.configWrite(bar, 4, to)
	if got := b.configRead(bar, 4); got != to || uint64(f.BAR()) != to {
		t.Fatalf("BAR at %#x after a move to %#x", got, to)
	}
	if g, _ := b.window(home); g != nil {
		t.Error("the old window still reaches the function")
	}
	if g, off := b.window(to + 0x1004); g != f || off != 0x1004 {
		t.Errorf("the new window reaches %v at %#x", g, off)
	}
	// Back home, and the window it left is free for another.
	b.configWrite(bar, 4, home)
	if g, _ := b.window(home); g != f {
		t.Error("moved back, the function is not at home")
	}
	if g, _ := b.window(to); g != nil {
		t.Error("moved back, the function is still at the other window")
	}
	if found := scan(b); len(found) != 4 {
		t.Errorf("functions %v", found)
	}
}

// A device added to a running guest's bus takes function 0 of a slot of its
// own, where a scan finds it, with its registers at a free window; the
// guest may assign it another.
func TestPCIHotAdd(t *testing.T) {
	b := hotBus(t, 10) // slot 1 full, slot 2 holding two
	d := &virtio.Net{}
	f, a, err := b.add(d)
	if err != nil {
		t.Fatal(err)
	}
	if a != (PCIAddress{3, 0}) || a.String() != "0000:00:03.0" {
		t.Fatalf("added at %v (%s), want slot 3", a, a)
	}
	found := scan(b)
	if len(found) != 12 || found[11] != 3*pciFunctions {
		t.Fatalf("functions %v", found)
	}
	at := uint64(3*pciFunctions) * virtio.PCIConfigSize
	if id := b.configRead(at, 4); id != 0x1041<<16|0x1af4 {
		t.Errorf("its IDs read %#x", id)
	}
	home := uint64(f.BAR())
	if g, _ := b.window(home); g != f {
		t.Fatalf("its window at %#x does not reach it", home)
	}
	if home != pciBARs+16*virtio.PCIWindowSize {
		t.Errorf("its window is %#x, want its index's", home)
	}
	to := uint64(pciBARs + 10*virtio.PCIWindowSize) // the first free one
	b.configWrite(at+0x10, 4, to)
	if g, _ := b.window(to); g != f || uint64(f.BAR()) != to {
		t.Errorf("assigned %#x, the function is at %#x", to, f.BAR())
	}
	// The next takes the slot after, and the first window free from its
	// own index on.
	g, a2, err := b.add(&virtio.Net{})
	if err != nil || a2 != (PCIAddress{4, 0}) || uint64(g.BAR()) != pciBARs+24*virtio.PCIWindowSize {
		t.Errorf("second added at %v, BAR %#x: %v", a2, g.BAR(), err)
	}
}

// A device taken off the bus is no longer found, nor reached, and takes
// no writes from a vCPU that found it before; its slot is taken again.
func TestPCIHotRemove(t *testing.T) {
	b := hotBus(t, 3)
	f, a, err := b.add(&virtio.Net{})
	if err != nil {
		t.Fatal(err)
	}
	bar := uint64(f.BAR())
	got, err := b.retire(a)
	if err != nil || got != f {
		t.Fatalf("retire: %v", err)
	}
	if found := scan(b); len(found) != 4 {
		t.Errorf("functions %v after the removal", found)
	}
	at := uint64(pciFunctions+a.index()) * virtio.PCIConfigSize
	if id := b.configRead(at, 4); id != 0xffffffff {
		t.Errorf("its configuration space reads %#x", id)
	}
	if g, _ := b.window(bar); g != nil {
		t.Error("its window still reaches it")
	}
	f.ConfigWrite(0x04, 2, 0x6) // a vCPU that found it before
	if v := f.ConfigRead(0x04, 2); v != 0xffff {
		t.Errorf("a retired function reads %#x", v)
	}
	if _, err := b.retire(a); err == nil {
		t.Error("retired twice")
	}
	g, a2, err := b.add(&virtio.Net{})
	if err != nil || a2 != a || g.BAR() != uint32(bar) {
		t.Errorf("added again at %v, BAR %#x: %v", a2, g.BAR(), err)
	}
	if found := scan(b); len(found) != 5 {
		t.Errorf("functions %v after adding again", found)
	}
}

// Every slot but the host bridge's can be added to, and then there is no
// room; a slot with functions is never added to.
func TestPCIHotAddFull(t *testing.T) {
	b := hotBus(t, 9) // slots 1 and 2
	for slot := 3; slot < pciSlots; slot++ {
		if free := b.freeSlots(); free != pciSlots-slot {
			t.Fatalf("before slot %d: %d free", slot, free)
		}
		if _, a, err := b.add(&virtio.Net{}); err != nil || a != (PCIAddress{slot, 0}) {
			t.Fatalf("slot %d: %v, %v", slot, a, err)
		}
	}
	if free := b.freeSlots(); free != 0 {
		t.Errorf("a full bus: %d free", free)
	}
	if _, _, err := b.add(&virtio.Net{}); err == nil {
		t.Error("added past the last slot")
	}
	// A bus with configuration space for its own devices alone takes none.
	small, _ := testBus(t, 3)
	if free := small.freeSlots(); free != 0 {
		t.Errorf("a bus with no room in configuration space: %d free", free)
	}
	if _, _, err := small.add(&virtio.Net{}); err == nil {
		t.Error("added to a bus with no room in configuration space")
	}
}

// The vCPUs find functions and windows while devices come and go and BARs
// move: run with -race.
func TestPCIViewRace(t *testing.T) {
	b := hotBus(t, 4)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for w := uint64(0); w < 40; w++ {
					if f, off := b.window(pciBARs + w*virtio.PCIWindowSize + 8); f != nil {
						f.Read(off, 4)
					}
				}
				scan(b)
			}
		})
	}
	for i := range 200 {
		f, a, err := b.add(&virtio.Net{})
		if err != nil {
			t.Fatal(err)
		}
		at := uint64(pciFunctions+a.index())*virtio.PCIConfigSize + 0x10
		b.configWrite(at, 4, uint64(pciBARs+(30+i%5)*virtio.PCIWindowSize))
		if _, err := b.retire(a); err != nil {
			t.Fatal(err)
		}
		_ = f
	}
	close(stop)
	wg.Wait()
	if found := scan(b); len(found) != 5 {
		t.Errorf("functions %v at the end", found)
	}
}

func TestDecodeMSI(t *testing.T) {
	for _, c := range []struct {
		addr uint64
		data uint32
		want delivery
	}{
		{0xfee00000, 0x40, delivery{0, 0, 0, 0x40}},    // fixed, physical, APIC 0
		{0xfee05000, 0x41, delivery{0, 0, 5, 0x41}},    // APIC 5
		{0xfee0300c, 0x0142, delivery{1, 1, 3, 0x42}},  // lowest priority, logical 3
		{0xfeeff004, 0x43, delivery{0, 1, 0xff, 0x43}}, // logical, all
		{0xfee02000, 0x0444, delivery{4, 0, 2, 0x44}},  // NMI
	} {
		mode, destMode, dest, vector := decodeMSI(c.addr, c.data)
		if got := (delivery{mode, destMode, dest, vector}); got != c.want {
			t.Errorf("decodeMSI(%#x, %#x) = %v, want %v", c.addr, c.data, got, c.want)
		}
	}
}

// Nothing a guest writes to configuration space or the registers may crash
// the host, or move or hide a function.
func FuzzPCI(f *testing.F) {
	f.Add(uint64(0x8010), uint64(0xffffffff), byte(4), false)
	f.Add(uint64(0x2000), uint64(0xfee00000), byte(8), true)
	f.Add(uint64(0x1004), uint64(1), byte(2), true)
	f.Fuzz(func(t *testing.T, at, val uint64, size byte, bar bool) {
		b, _ := testBus(t, 3)
		n := []int{1, 2, 4, 8}[size%4]
		for i := range uint64(8) { // the same access, and some near it
			if bar {
				gpa := pciBARs + (at+i*4)%(4*virtio.PCIWindowSize)
				if fn, off := b.window(gpa); fn != nil {
					fn.Write(off, n, val+i)
					fn.Read(off, n)
				}
				continue
			}
			off := (at + i*4) % (1 << 20)
			b.configWrite(off, n, val+i)
			b.configRead(off, n)
		}
		if found := scan(b); len(found) != 4 {
			t.Fatalf("functions %v are left", found)
		}
		// However the BARs moved, no two functions share a window.
		seen := map[uint32]bool{}
		for _, fn := range b.functions() {
			if bar := fn.BAR(); seen[bar] {
				t.Fatalf("two functions at %#x", bar)
			} else {
				seen[bar] = true
			}
		}
	})
}

// TestFreeBSDBus checks what FreeBSD looks for: a host bridge that is PCI
// Express, without which it uses no MSI, and functions with two BARs.
func TestFreeBSDBus(t *testing.T) {
	for _, freebsd := range []bool{false, true} {
		b := newPCIBus([]virtio.Device{&virtio.Blk{}}, noMem{}, make([]byte, pciConfigBytes(1)), freebsd, nil, t.Logf)
		found := false
		if b.configRead(0x06, 2)&0x10 != 0 {
			found = b.configRead(b.configRead(0x34, 1), 1) == 0x10
		}
		second := b.configRead(pciFunctions*virtio.PCIConfigSize+0x14, 4) != 0
		if found != freebsd || second != freebsd {
			t.Errorf("for FreeBSD %v: PCI Express %v, a second BAR %v", freebsd, found, second)
		}
	}
}
