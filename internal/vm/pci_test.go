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
// deliveries it makes.
func testBus(t testing.TB, n int) (*pciBus, func() []delivery) {
	t.Helper()
	var devices []virtio.Device
	for i := range n {
		devices = append(devices, &virtio.Blk{Serial: fmt.Sprint(i)})
	}
	var mu sync.Mutex
	var got []delivery
	b := newPCIBus(devices, noMem{}, make([]byte, pciConfigBytes(n)), func(mode, destMode, dest, vector uint32) error {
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

// A guest learns a BAR's size by writing ones to it, and cannot move it.
func TestPCIBARSizing(t *testing.T) {
	b, _ := testBus(t, 10)
	for i := range 10 {
		bar := uint64(pciFunctions+i)*virtio.PCIConfigSize + 0x10
		home := b.configRead(bar, 4)
		if f, off := b.window(home); f != b.functions[i] || off != 0 {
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
	})
}
