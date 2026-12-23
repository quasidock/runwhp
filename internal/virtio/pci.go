package virtio

import "sync"

// A virtio device as a PCI function (virtio spec 4.1): a configuration space
// whose capabilities say where in BAR 0 its registers lie, and MSI-X
// vectors, one for configuration changes and one for all queues, or for each
// queue. There is no INTx interrupt and no legacy interface, and, though the
// spec wants one, no capability for reaching the registers through
// configuration space, which Linux does not use.

// PCIWindowSize is the size of a function's registers: its BAR 0, or with
// PCIOptions.TableBAR its two BARs, half of it each, one after the other.
const PCIWindowSize = 0x4000

// What lies where in the window. The MSI-X table and its pending bits have
// pages of their own, which with PCIOptions.TableBAR are BAR 1.
const (
	barCommon  = 0x0000
	barISR     = 0x0100
	barDevice  = 0x0200
	barNotify  = 0x1000 // a 32-bit word for each queue
	barTable   = 0x2000
	barPending = 0x3000

	barCommonLen = 0x38
	barDeviceLen = 0x100
)

// PCI configuration space.
const (
	pciCommand       = 0x04
	pciStatus        = 0x06
	pciHeaderType    = 0x0e
	pciBAR0          = 0x10
	pciBAR1          = 0x14
	pciSubsystem     = 0x2c
	pciCapPointer    = 0x34
	pciInterruptLine = 0x3c

	pciCommandMemory = 1 << 1
	pciCommandMask   = 1<<1 | 1<<2 | 1<<10 // memory, bus master, INTx disabled
	pciStatusCaps    = 1 << 4
	pciMultiFunction = 0x80

	pciCapMSIX   = 0x11
	pciCapVendor = 0x09

	msixEnable = 1 << 15
	msixMask   = 1 << 14

	pciVendorVirtio = 0x1af4
	pciDeviceVirtio = 0x1040 // and the device's virtio ID
)

// Virtio's structures, as its capabilities name them.
const (
	capCommon = 1
	capNotify = 2
	capISR    = 3
	capDevice = 4
)

// Where the capabilities lie in configuration space.
const (
	cfgMSIX   = 0x40
	cfgCommon = 0x50
	cfgNotify = 0x60
	cfgISR    = 0x74
	cfgDevice = 0x84
)

// noVector is VIRTIO_MSI_NO_VECTOR.
const noVector = 0xffff

// VectorDevice is implemented by devices whose queues may have an interrupt
// vector each, rather than one for all of them. It is worth it if each queue
// serves a vCPU of its own: the interrupt then comes to the vCPU that asked,
// instead of waking another.
type VectorDevice interface {
	QueueVectors() bool
}

// PCI is a virtio device as a PCI function.
type PCI struct {
	t    *Transport
	msix *msix
	logf func(format string, a ...any)

	// vectors and configVector are guarded by the transport's lock.
	vectors      []uint16
	configVector uint16

	mu      sync.Mutex // guards cfg, bar and retired
	cfg     []byte     // its configuration space, a page that the guest reads itself
	bar     uint32
	split   bool // PCIOptions.TableBAR
	move    func(from, to uint32) bool
	retired bool
}

// PCIConfigSize is the size of a function's page of configuration space.
const PCIConfigSize = 0x1000

// PCIOptions is where a PCI function lies and what it works with.
type PCIOptions struct {
	// BAR is the guest address of BAR 0, a multiple of PCIWindowSize, until
	// the guest moves it.
	BAR uint32
	// TableBAR puts the MSI-X table in a BAR of its own, for a driver that
	// takes each BAR for one use alone, as FreeBSD's does. The registers
	// then stay where they are: Linux, which finds devices as it runs,
	// could move the two apart.
	TableBAR bool
	// Multi says that the slot has more functions than this one.
	Multi bool
	// Config is the function's configuration space, PCIConfigSize zeros.
	Config []byte
	// Deliver sends an MSI message.
	Deliver func(addr uint64, data uint32)
	// Move, if set, is asked whether BAR 0 may move from one address to
	// another, as the guest assigns it one: Linux does, for a function it
	// finds as it rescans the bus. It is called with the function's lock
	// held. Without it, or if it says no, BAR 0 stays where it is.
	Move func(from, to uint32) bool
	// Logf receives diagnostics.
	Logf func(format string, a ...any)
}

// NewPCI makes dev a PCI function.
func NewPCI(dev Device, mem Memory, o PCIOptions) *PCI {
	n := dev.NumQueues()
	vectors := 2
	if v, ok := dev.(VectorDevice); ok && v.QueueVectors() {
		vectors = 1 + n
	}
	p := &PCI{bar: o.BAR, split: o.TableBAR, cfg: o.Config, logf: o.Logf, move: o.Move, configVector: noVector, vectors: make([]uint16, n), msix: newMSIX(vectors, o.Deliver)}
	for i := range p.vectors {
		p.vectors[i] = noVector
	}
	id := dev.DeviceID()
	c := p.cfg
	le.PutUint16(c[0x00:], pciVendorVirtio)
	le.PutUint16(c[0x02:], uint16(pciDeviceVirtio+id))
	le.PutUint16(c[pciStatus:], pciStatusCaps)
	c[0x08] = 1 // revision: not transitional
	class := [3]byte{0x00, 0x00, 0xff}
	switch id {
	case 1:
		class = [3]byte{0x00, 0x00, 0x02} // Ethernet controller
	case 2:
		class = [3]byte{0x00, 0x80, 0x01} // mass storage controller, other
	}
	copy(c[0x09:], class[:])
	if o.Multi {
		c[pciHeaderType] = pciMultiFunction
	}
	le.PutUint32(c[pciBAR0:], o.BAR)
	le.PutUint16(c[pciSubsystem:], pciVendorVirtio)
	le.PutUint16(c[pciSubsystem+2:], uint16(0x40+id))
	c[pciCapPointer] = cfgMSIX

	c[cfgMSIX], c[cfgMSIX+1] = pciCapMSIX, cfgCommon
	le.PutUint16(c[cfgMSIX+2:], uint16(p.msix.size()-1))   // the table's size, less one
	table, pending := uint32(barTable), uint32(barPending) // in BAR 0
	if o.TableBAR {
		le.PutUint32(c[pciBAR1:], o.BAR+barTable)
		table, pending = 0|1, (barPending-barTable)|1 // in BAR 1
	}
	le.PutUint32(c[cfgMSIX+4:], table)
	le.PutUint32(c[cfgMSIX+8:], pending)
	structure := func(at, next, length int, kind byte, off, size uint32) {
		c[at], c[at+1], c[at+2], c[at+3] = pciCapVendor, byte(next), byte(length), kind
		le.PutUint32(c[at+8:], off) // c[at+4], the BAR, is 0
		le.PutUint32(c[at+12:], size)
	}
	structure(cfgCommon, cfgNotify, 16, capCommon, barCommon, barCommonLen)
	structure(cfgNotify, cfgISR, 20, capNotify, barNotify, uint32(4*n))
	le.PutUint32(c[cfgNotify+16:], 4) // notify_off_multiplier
	structure(cfgISR, cfgDevice, 16, capISR, barISR, 4)
	structure(cfgDevice, 0, 16, capDevice, barDevice, barDeviceLen)

	p.t = NewTransport(dev, mem, p.raise)
	return p
}

// Transport is the device's transport.
func (p *PCI) Transport() *Transport { return p.t }

// raise interrupts the guest for queue q, or for a change to the device's
// configuration if q is negative, with the transport's lock held.
func (p *PCI) raise(q int) {
	switch {
	case q < 0:
		p.msix.raise(p.configVector)
	case q < len(p.vectors):
		p.msix.raise(p.vectors[q])
	}
}

// Interrupts is how many interrupts the function has sent.
func (p *PCI) Interrupts() uint64 { return p.msix.sent.Load() }

// BAR is where BAR 0 is now.
func (p *PCI) BAR() uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bar
}

// Retire takes the function off its bus: its configuration space reads as
// a function that is not there, it takes no writes, and its MSI-X
// vectors send nothing more. The driver must have let go of the device.
func (p *PCI) Retire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.retired = true
	for i := range p.cfg {
		p.cfg[i] = 0xff
	}
	p.msix.control(false, true)
}

// ConfigRead serves a read of size bytes at off in configuration space.
func (p *PCI) ConfigRead(off, size int) uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retired {
		return ^uint32(0) >> (32 - 8*min(size, 4))
	}
	var val uint32
	for i := 0; i < size && i < 4; i++ {
		b := byte(0)
		if off >= 0 && off+i < len(p.cfg) {
			b = p.cfg[off+i]
		}
		val |= uint32(b) << (8 * i)
	}
	return val
}

// ConfigWrite serves a write. What the guest may not change is dropped. An
// address of its own for BAR 0 is taken if Move allows it; otherwise it is
// told the BAR's size, and to find it where it was.
func (p *PCI) ConfigWrite(off, size int, val uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retired {
		return
	}
	c := p.cfg
	for i := 0; i < size && i < 4; i++ {
		b := byte(val >> (8 * i))
		switch at := off + i; at {
		case pciCommand, pciCommand + 1:
			shift := 8 * (at - pciCommand)
			c[at] = b & byte(uint16(pciCommandMask)>>shift)
		case pciInterruptLine:
			c[at] = b
		case cfgMSIX + 3:
			c[at] = c[at]&^(0xc0) | b&0xc0
		}
	}
	switch {
	case p.split && (off == pciBAR0 || off == pciBAR1) && size == 4:
		at := p.bar
		if off == pciBAR1 {
			at += barTable
		}
		switch val {
		case ^uint32(0):
			at = ^uint32(PCIWindowSize/2 - 1) // how large it is
		case at:
		default:
			p.logf("the guest moves BAR %d of virtio device %d to %#x: refused", (off-pciBAR0)/4, p.t.dev.DeviceID(), val)
		}
		le.PutUint32(c[off:], at)
	case off == pciBAR0 && size == 4:
		switch val {
		case ^uint32(0):
			val = ^uint32(PCIWindowSize - 1) // how large it is
		case p.bar:
		default:
			if p.move != nil && p.move(p.bar, val) {
				p.bar = val
				break
			}
			p.logf("the guest moves virtio device %d's registers to %#x: refused", p.t.dev.DeviceID(), val)
			val = p.bar
		}
		le.PutUint32(c[pciBAR0:], val)
	}
	control := le.Uint16(c[cfgMSIX+2:])
	p.msix.control(control&msixEnable != 0, control&msixMask != 0)
}

// Read serves a read of size bytes at off in the function's window.
func (p *PCI) Read(off uint64, size int) uint64 {
	switch {
	case off >= barPending:
		return p.msix.readPending(off-barPending, size)
	case off >= barTable:
		return p.msix.read(off-barTable, size)
	case off >= barNotify:
		return 0
	}
	t := p.t
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case off >= barDevice:
		return configBytes(t.dev.Config(), off-barDevice, size)
	case off >= barCommon+barCommonLen:
		return 0 // the ISR status too: there is no INTx to read it for
	}
	return p.readCommon(off)
}

// Write serves a write of size bytes at off in the function's window.
func (p *PCI) Write(off uint64, size int, val uint64) {
	switch {
	case off >= barPending:
		return
	case off >= barTable:
		p.msix.write(off-barTable, size, val)
		return
	case off >= barNotify:
		if after := p.t.notify(int(off-barNotify) / 4); after != nil {
			after()
		}
		return
	case off >= barCommonLen:
		return
	}
	p.t.lock()
	defer p.t.unlock()
	p.writeCommon(off, size, val)
}

// Offsets in struct virtio_pci_common_cfg.
const (
	commonDevFeatSel   = 0x00
	commonDevFeatures  = 0x04
	commonDrvFeatSel   = 0x08
	commonDrvFeatures  = 0x0c
	commonConfigVector = 0x10
	commonNumQueues    = 0x12
	commonStatus       = 0x14
	commonConfigGen    = 0x15
	commonQueueSel     = 0x16
	commonQueueSize    = 0x18
	commonQueueVector  = 0x1a
	commonQueueEnable  = 0x1c
	commonQueueNotify  = 0x1e
	commonQueueDesc    = 0x20
	commonQueueDriver  = 0x28
	commonQueueDevice  = 0x30
)

func (p *PCI) readCommon(off uint64) uint64 {
	t := p.t
	q := t.selected()
	switch off {
	case commonDevFeatSel:
		return uint64(t.devFeatureSel)
	case commonDevFeatures:
		return t.offered()
	case commonDrvFeatSel:
		return uint64(t.drvFeatureSel)
	case commonDrvFeatures:
		if t.drvFeatureSel > 1 {
			return 0
		}
		return t.drvFeatures >> (32 * t.drvFeatureSel) & 0xffffffff
	case commonConfigVector:
		return uint64(p.configVector)
	case commonNumQueues:
		return uint64(len(t.queues))
	case commonStatus:
		return uint64(t.status)
	case commonConfigGen:
		return uint64(t.configGen)
	case commonQueueSel:
		return uint64(t.queueSel)
	}
	if q == nil {
		return 0 // a queue size of 0: there is no such queue
	}
	half := func(v uint64) uint64 { return v >> (8 * (off & 4)) & 0xffffffff }
	switch off {
	case commonQueueSize:
		if q.Size == 0 {
			return uint64(maxQueueSize(t.dev, int(t.queueSel)))
		}
		return uint64(q.Size)
	case commonQueueVector:
		return uint64(p.vectors[t.queueSel])
	case commonQueueEnable:
		if q.Ready {
			return 1
		}
	case commonQueueNotify:
		return uint64(t.queueSel)
	case commonQueueDesc, commonQueueDesc + 4:
		return half(q.Desc)
	case commonQueueDriver, commonQueueDriver + 4:
		return half(q.Avail)
	case commonQueueDevice, commonQueueDevice + 4:
		return half(q.Used)
	}
	return 0
}

func (p *PCI) writeCommon(off uint64, size int, val uint64) {
	t := p.t
	q := t.selected()
	// A vector the table has not reads back as none, which refuses it.
	vector := func() uint16 {
		if int(uint16(val)) < p.msix.size() {
			return uint16(val)
		}
		return noVector
	}
	switch off {
	case commonDevFeatSel:
		t.devFeatureSel = uint32(val)
	case commonDrvFeatSel:
		t.drvFeatureSel = uint32(val)
	case commonDrvFeatures:
		t.accept(uint32(val))
	case commonConfigVector:
		p.configVector = vector()
	case commonStatus:
		t.setStatus(uint32(val) & 0xff)
		if val&0xff == 0 {
			p.configVector = noVector
			for i := range p.vectors {
				p.vectors[i] = noVector
			}
		}
	case commonQueueSel:
		t.queueSel = uint32(val) & 0xffff
	}
	if q == nil {
		return
	}
	set := func(a *uint64) {
		switch {
		case size == 8:
			*a = val
		case off&4 == 0:
			*a = *a&^0xffffffff | val&0xffffffff
		default:
			*a = *a&0xffffffff | val<<32
		}
	}
	switch off {
	case commonQueueSize:
		q.Size = uint32(val) & 0xffff
	case commonQueueVector:
		p.vectors[t.queueSel] = vector()
	case commonQueueEnable:
		if val&1 != 0 {
			t.enable(q, true)
		}
	case commonQueueDesc, commonQueueDesc + 4:
		set(&q.Desc)
	case commonQueueDriver, commonQueueDriver + 4:
		set(&q.Avail)
	case commonQueueDevice, commonQueueDevice + 4:
		set(&q.Used)
	}
}
