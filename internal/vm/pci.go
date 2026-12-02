package vm

import (
	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/virtio"
)

// The guest's PCI bus: bus 0 alone, with a host bridge in slot 0 and the
// virtio devices in the functions of the slots after it, in order.
const (
	pciSlots     = 32
	pciFunctions = 8
	// pciDevices is how many devices the bus has room for.
	pciDevices = (pciSlots - 1) * pciFunctions

	// pciBARs is where the devices' registers lie, and pciECAM the bus's
	// configuration space, which ends the registers' window.
	pciBARs = LowMemoryEnd
	pciECAM = boot.ECAMBase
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

// pciBus serves the bus's configuration space and its functions' registers.
type pciBus struct {
	functions []*virtio.PCI // from slot 1, function 0 on
	// config is configuration space from slot 0 on, as far as there are
	// devices. The guest has it mapped, read-only, so that only its writes
	// exit.
	config []byte
}

// pciConfigBytes is how much configuration space n devices need: whole
// slots, so that Linux, which looks at each slot's function 0, reads what is
// there.
func pciConfigBytes(n int) int {
	slots := 1 + (n+pciFunctions-1)/pciFunctions
	return slots * pciFunctions * virtio.PCIConfigSize
}

// newPCIBus puts devices on a bus whose configuration space is config,
// pciConfigBytes of it. request delivers an interrupt to the local APICs.
func newPCIBus(devices []virtio.Device, mem virtio.Memory, config []byte, request func(deliveryMode, destMode, destination, vector uint32) error, logf func(string, ...any)) *pciBus {
	b := &pciBus{config: config}
	for i := range config {
		config[i] = 0xff // what a function that is not there reads as
	}
	page := func(i int) []byte {
		p := config[i*virtio.PCIConfigSize:][:virtio.PCIConfigSize]
		clear(p)
		return p
	}
	copy(page(0), hostBridge[:])
	deliver := func(addr uint64, data uint32) {
		mode, destMode, dest, vector := decodeMSI(addr, data)
		if err := request(mode, destMode, dest, vector); err != nil {
			logf("interrupt not delivered (MSI %#x, %#x): %v", addr, data, err)
		}
	}
	for i, d := range devices {
		b.functions = append(b.functions, virtio.NewPCI(d, mem, virtio.PCIOptions{
			BAR:     uint32(pciBARs + i*virtio.PCIWindowSize),
			Multi:   i%pciFunctions == 0 && i+1 < len(devices),
			Config:  page(pciFunctions + i),
			Deliver: deliver,
			Logf:    logf,
		}))
	}
	return b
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
	if i < pciFunctions || i-pciFunctions >= uint64(len(b.functions)) {
		return nil
	}
	return b.functions[i-pciFunctions]
}

// window returns the function whose registers gpa lies in, and gpa's offset
// in them.
func (b *pciBus) window(gpa uint64) (*virtio.PCI, uint64) {
	if gpa < pciBARs {
		return nil, 0
	}
	if i := (gpa - pciBARs) / virtio.PCIWindowSize; i < uint64(len(b.functions)) {
		return b.functions[i], (gpa - pciBARs) % virtio.PCIWindowSize
	}
	return nil, 0
}

// inECAM reports whether the n bytes at gpa are in the bus's configuration
// space.
func inECAM(gpa uint64, n int) bool {
	return gpa >= pciECAM && gpa+uint64(n) <= pciECAM+boot.ECAMSize
}

// interrupts is how many interrupts the functions have sent.
func (b *pciBus) interrupts() (n uint64) {
	for _, f := range b.functions {
		n += f.Interrupts()
	}
	return n
}
