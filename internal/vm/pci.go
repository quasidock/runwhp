package vm

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/virtio"
)

// The guest's PCI bus: bus 0 alone, with a host bridge in slot 0 and the
// virtio devices in the functions of the slots after it, in order. A device
// added while the guest runs takes function 0 of a slot that has none, and
// the guest finds it as it rescans the bus.
const (
	pciSlots     = 32
	pciFunctions = 8
	// pciDevices is how many devices the bus has room for.
	pciDevices = (pciSlots - 1) * pciFunctions

	// pciBARs is where the devices' registers lie, and pciECAM the bus's
	// configuration space, which ends the registers' window.
	pciBARs = LowMemoryEnd
	pciECAM = boot.ECAMBase
	// pciWindows is how many functions' registers the window has room for.
	pciWindows = (pciECAM - pciBARs) / virtio.PCIWindowSize
)

// cpuVectors is how many of each vCPU's interrupt vectors devices may count
// on: Linux has some 200 for them, after its own.
const cpuVectors = 200

// MaxDevices is how many virtio devices a guest with cpus vCPUs can have.
// Interrupt vectors run out before the bus does. Linux reserves the vector of
// a disk's queue on every vCPU that the queue serves, which is every one
// however many queues the disk has, and the vector for its configuration on
// a single one. The limit is for a guest of disks; other devices take less.
func MaxDevices(cpus int) int {
	cpus = max(cpus, 1)
	return min(pciDevices, cpuVectors*cpus/(cpus+1))
}

// PCIAddress is where a function lies on the bus.
type PCIAddress struct{ Slot, Function int }

// String is the address as Linux names the device: domain, bus, slot and
// function.
func (a PCIAddress) String() string { return fmt.Sprintf("0000:00:%02x.%x", a.Slot, a.Function) }

func addressOf(i int) PCIAddress { return PCIAddress{1 + i/pciFunctions, i % pciFunctions} }

func (a PCIAddress) index() int { return (a.Slot-1)*pciFunctions + a.Function }

// pciBus serves the bus's configuration space and its functions' registers.
// The vCPUs find functions through a view that is never changed, only
// replaced, so that finding one takes no lock; mu orders the changes.
type pciBus struct {
	view atomic.Pointer[busView]
	mu   sync.Mutex
	// config is the whole of configuration space, from slot 0 on. The
	// guest has it mapped, read-only, so that only its writes exit, and
	// finds a function as soon as its page is written.
	config  []byte
	mem     virtio.Memory
	deliver func(addr uint64, data uint32)
	logf    func(string, ...any)
	// tableBAR is virtio.PCIOptions.TableBAR, for every function.
	tableBAR bool
	// retiredInterrupts counts what functions taken off the bus sent.
	retiredInterrupts atomic.Uint64
}

// busView is the bus as the vCPUs see it at one moment.
type busView struct {
	// functions is each function by its index, from slot 1, function 0 on.
	functions [pciDevices]*virtio.PCI
	// windows is the function whose registers lie at each window from
	// pciBARs, as far as the last that has one.
	windows []*virtio.PCI
	// n counts the functions.
	n int
}

// pciConfigBytes is how much configuration space n devices need: whole
// slots, so that Linux, which looks at each slot's function 0, reads what is
// there.
func pciConfigBytes(n int) int {
	slots := 1 + (n+pciFunctions-1)/pciFunctions
	return slots * pciFunctions * virtio.PCIConfigSize
}

// newPCIBus puts devices on a bus whose configuration space is config, all
// of it for a bus that takes devices while the guest runs, or
// pciConfigBytes of it for one that never does. freebsd lays the bus out for
// FreeBSD's drivers. request delivers an interrupt to the local APICs.
func newPCIBus(devices []virtio.Device, mem virtio.Memory, config []byte, freebsd bool, request func(deliveryMode, destMode, destination, vector uint32) error, logf func(string, ...any)) *pciBus {
	b := &pciBus{config: config, mem: mem, tableBAR: freebsd, logf: logf}
	for i := range config {
		config[i] = 0xff // what a function that is not there reads as
	}
	bridge := b.page(0)
	copy(bridge, hostBridge[:])
	if freebsd {
		// FreeBSD uses MSI only below a chipset it knows for PCI Express,
		// by its bridge's capability: version 2, a root complex's
		// integrated endpoint.
		bridge[0x06] = 0x10 // status: there are capabilities
		bridge[0x34] = 0x40
		copy(bridge[0x40:], []byte{0x10, 0x00, 0x92, 0x00})
	}
	b.deliver = func(addr uint64, data uint32) {
		mode, destMode, dest, vector := decodeMSI(addr, data)
		if err := request(mode, destMode, dest, vector); err != nil {
			logf("interrupt not delivered (MSI %#x, %#x): %v", addr, data, err)
		}
	}
	v := &busView{windows: make([]*virtio.PCI, len(devices))}
	for i, d := range devices {
		f := b.function0(d, i, i%pciFunctions == 0 && i+1 < len(devices))
		v.functions[i], v.windows[i] = f, f
	}
	v.n = len(devices)
	b.view.Store(v)
	return b
}

// page is configuration page i, from slot 0's function 0, cleared.
func (b *pciBus) page(i int) []byte {
	p := b.config[i*virtio.PCIConfigSize:][:virtio.PCIConfigSize]
	clear(p)
	return p
}

// function0 makes d function i, with its registers in window i until the
// guest moves them.
func (b *pciBus) function0(d virtio.Device, i int, multi bool) *virtio.PCI {
	return virtio.NewPCI(d, b.mem, virtio.PCIOptions{
		BAR:      uint32(pciBARs + i*virtio.PCIWindowSize),
		TableBAR: b.tableBAR,
		Multi:    multi,
		Config:   b.page(pciFunctions + i),
		Deliver:  b.deliver,
		Move:     b.move,
		Logf:     b.logf,
	})
}

// add puts d on the bus as function 0 of the first slot that has no
// function at all: Linux reads whether a slot has others as it finds
// function 0, and never looks for one added later. Its registers are at
// the first window free from the slot's own on; the guest assigns them a
// window of its own as it finds the function.
// freeSlots is how many devices add has room for: empty slots, and
// windows for their registers.
func (b *pciBus) freeSlots() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.view.Load()
	slots := 0
	for at := 0; at < pciDevices; at += pciFunctions {
		if (pciFunctions+at+pciFunctions)*virtio.PCIConfigSize > len(b.config) {
			break
		}
		if !slotUsed(v, at) {
			slots++
		}
	}
	windows := pciWindows
	for _, f := range v.windows {
		if f != nil {
			windows--
		}
	}
	return min(slots, windows)
}

func (b *pciBus) add(d virtio.Device) (*virtio.PCI, PCIAddress, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.view.Load()
	i := -1
	for at := 0; at < pciDevices && i < 0; at += pciFunctions {
		if (pciFunctions+at+pciFunctions)*virtio.PCIConfigSize > len(b.config) {
			break
		}
		if !slotUsed(old, at) {
			i = at
		}
	}
	if i < 0 {
		return nil, PCIAddress{}, errors.New("the guest's PCI bus has no free slot")
	}
	w := i
	for w < len(old.windows) && old.windows[w] != nil {
		w++
	}
	if w >= pciWindows {
		return nil, PCIAddress{}, errors.New("the guest's PCI bus has no free window for registers")
	}
	f := virtio.NewPCI(d, b.mem, virtio.PCIOptions{
		BAR:      uint32(pciBARs + w*virtio.PCIWindowSize),
		TableBAR: b.tableBAR,
		Config:   b.page(pciFunctions + i),
		Deliver:  b.deliver,
		Move:     b.move,
		Logf:     b.logf,
	})
	v := old.clone(max(len(old.windows), w+1))
	v.functions[i], v.windows[w] = f, f
	v.n++
	b.view.Store(v)
	return f, addressOf(i), nil
}

// slotUsed reports whether any function of the slot whose function 0 is
// index at is on the bus.
func slotUsed(v *busView, at int) bool {
	for fn := range pciFunctions {
		if v.functions[at+fn] != nil {
			return true
		}
	}
	return false
}

// retire takes function a off the bus: the guest no longer finds it, nor
// reaches its registers, and the slot is free again. The guest must have
// let go of it first.
func (b *pciBus) retire(a PCIAddress) (*virtio.PCI, error) {
	b.mu.Lock()
	i := a.index()
	old := b.view.Load()
	if a.Slot < 1 || a.Slot >= pciSlots || a.Function < 0 || a.Function >= pciFunctions || old.functions[i] == nil {
		b.mu.Unlock()
		return nil, fmt.Errorf("no PCI function at %s", a)
	}
	f := old.functions[i]
	v := old.clone(len(old.windows))
	v.functions[i] = nil
	for w, g := range v.windows {
		if g == f {
			v.windows[w] = nil
		}
	}
	v.n--
	b.view.Store(v)
	b.mu.Unlock()
	// A vCPU that found f before the view changed may still reach it:
	// retired, it takes no writes and reads as nothing.
	f.Retire()
	b.retiredInterrupts.Add(f.Interrupts())
	return f, nil
}

// move has the function whose registers are at window from take window to,
// as the guest asks: to must be a window no other function has. It is
// called with the function's lock held.
func (b *pciBus) move(from, to uint32) bool {
	if to < pciBARs || to >= pciECAM || to%virtio.PCIWindowSize != 0 || from < pciBARs {
		return false
	}
	wf, wt := int(from-pciBARs)/virtio.PCIWindowSize, int(to-pciBARs)/virtio.PCIWindowSize
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.view.Load()
	if wf >= len(old.windows) || old.windows[wf] == nil || wt < len(old.windows) && old.windows[wt] != nil {
		return false
	}
	v := old.clone(max(len(old.windows), wt+1))
	v.windows[wt], v.windows[wf] = v.windows[wf], nil
	b.view.Store(v)
	return true
}

func (v *busView) clone(windows int) *busView {
	c := &busView{functions: v.functions, windows: make([]*virtio.PCI, windows), n: v.n}
	copy(c.windows, v.windows)
	return c
}

// decodeMSI reads an MSI message as the local APICs do: the destination and
// its mode are in the address, the vector and the delivery mode in the data.
func decodeMSI(addr uint64, data uint32) (deliveryMode, destMode, destination, vector uint32) {
	return data >> 8 & 7, uint32(addr >> 2 & 1), uint32(addr >> 12 & 0xff), data & 0xff
}

// hostBridge is the start of slot 0's configuration space: QEMU's generic
// host bridge.
var hostBridge = [64]byte{0x36, 0x1b, 0x08, 0x00, 0x0a: 0x00, 0x0b: 0x06}

// configRead serves a read at off in configuration space: the slot and
// function from bit 15 and bit 12 on. Most reads find the mapping instead,
// and never come here.
func (b *pciBus) configRead(off uint64, size int) uint64 {
	if f := b.function(off); f != nil {
		return uint64(f.ConfigRead(int(off%virtio.PCIConfigSize), size))
	}
	var val uint64
	for i := range uint64(size) {
		c := byte(0xff)
		if off+i < virtio.PCIConfigSize && off+i < uint64(len(b.config)) {
			c = b.config[off+i] // the host bridge
		}
		val |= uint64(c) << (8 * i)
	}
	return val
}

func (b *pciBus) configWrite(off uint64, size int, val uint64) {
	if f := b.function(off); f != nil {
		f.ConfigWrite(int(off%virtio.PCIConfigSize), size, uint32(val))
	}
}

// function returns the function at off in configuration space, or nil if
// there is none, or it is the host bridge.
func (b *pciBus) function(off uint64) *virtio.PCI {
	i := off / virtio.PCIConfigSize
	if i < pciFunctions || i-pciFunctions >= pciDevices {
		return nil
	}
	return b.view.Load().functions[i-pciFunctions]
}

// window returns the function whose registers gpa lies in, and gpa's offset
// in them.
func (b *pciBus) window(gpa uint64) (*virtio.PCI, uint64) {
	if gpa < pciBARs {
		return nil, 0
	}
	v := b.view.Load()
	if i := (gpa - pciBARs) / virtio.PCIWindowSize; i < uint64(len(v.windows)) {
		if f := v.windows[i]; f != nil {
			return f, (gpa - pciBARs) % virtio.PCIWindowSize
		}
	}
	return nil, 0
}

// functions lists the functions on the bus, in order.
func (b *pciBus) functions() []*virtio.PCI {
	v := b.view.Load()
	out := make([]*virtio.PCI, 0, v.n)
	for _, f := range v.functions {
		if f != nil {
			out = append(out, f)
		}
	}
	return out
}

// inECAM reports whether the n bytes at gpa are in the bus's configuration
// space.
func inECAM(gpa uint64, n int) bool {
	return gpa >= pciECAM && gpa+uint64(n) <= pciECAM+boot.ECAMSize
}

// interrupts is how many interrupts the functions have sent, those taken off
// the bus included.
func (b *pciBus) interrupts() (n uint64) {
	for _, f := range b.functions() {
		n += f.Interrupts()
	}
	return n + b.retiredInterrupts.Load()
}
