// Package virtio implements virtio 1.x devices over the virtio-mmio transport
// with split virtqueues. Devices reach guest memory through the Memory
// interface and signal the guest through a callback, so nothing here depends
// on the hypervisor and everything can be tested against a byte slice.
//
// Each Transport has a lock. The VMM's register accesses take it, and so does
// Do, through which a device works on its queues from other goroutines while
// the guest runs: the console, for instance, writes output and delivers input
// without holding up the vCPU. A ParallelDevice has a lock for each queue
// besides, which kicks and DoQueue take alone.
//
// Every device offers VIRTIO_RING_F_EVENT_IDX. A driver that takes it, as
// Linux does, asks through the rings for interrupts only once it has taken
// what it had, and the device asks for notifications only once it has run
// out of chains, so neither side causes VM exits the other does not need.
package virtio

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
)

var le = binary.LittleEndian

// Memory gives access to guest RAM.
type Memory interface {
	// Slice returns the guest memory backing [addr, addr+n), or false if any
	// of it is not RAM.
	Slice(addr, n uint64) ([]byte, bool)
}

// Discarder is implemented by guest memory that can give RAM back to the
// host.
type Discarder interface {
	// Contains reports whether [addr, addr+n) is all RAM, without
	// touching it.
	Contains(addr, n uint64) bool
	// Discard gives back the RAM in [addr, addr+n), which the guest no
	// longer uses, and reports false if it is not all RAM.
	Discard(addr, n uint64) bool
}

// Device is the device-specific half of a virtio device.
//
// Config, Notify and Reset are called with the transport's lock held, so they
// may use t.Queue and t.Interrupt directly but must not call t.Do.
type Device interface {
	DeviceID() uint32
	Features() uint64
	Config() []byte
	NumQueues() int
	// Notify is called when the driver kicks queue q.
	Notify(t *Transport, q int)
	// Reset is called when the driver resets the device.
	Reset()
}

// Feature bits common to all devices. The transport offers
// FeatRingEventIdx for every device.
const (
	FeatRingEventIdx = 1 << 29
	FeatVersion1     = 1 << 32
)

// statusDriverOK is the DRIVER_OK bit of the device status: the driver has set
// the device up.
const statusDriverOK = 4

// WindowSize is the size of one device's MMIO register window.
const WindowSize = 0x1000

// Transport is the device's half of a virtio transport, and, for now, a
// virtio-mmio register window.
type Transport struct {
	mu     sync.Mutex
	closed bool
	// queueMu has a lock for each queue of a ParallelDevice, and is empty
	// for any other. Work on one queue takes its lock alone; whatever changes
	// the device or a queue's setup takes mu and then all of them.
	queueMu []sync.Mutex

	dev   Device
	mem   Memory
	raise func(q int)

	status        uint32
	driven        bool
	devFeatureSel uint32
	drvFeatureSel uint32
	drvFeatures   uint64
	intStatus     atomic.Uint32
	queueSel      uint32
	queues        []Queue
}

// Deferrer is implemented by devices that do some of a notification's work
// on the vCPU that sent it, but without the transport's lock, so other
// vCPUs can use the device meanwhile. NotifyDeferred is called instead of
// Notify, with the lock held, and the work it returns, if any, runs once
// the lock is released. That work uses t.Do like any other goroutine.
type Deferrer interface {
	NotifyDeferred(t *Transport, q int) func()
}

// ParallelDevice is implemented by devices whose queues can be worked on at
// once: Notify and NotifyDeferred are called for one queue while another is
// served, each with its own queue's lock held. Reset is called with all of
// them held, and Config with none.
type ParallelDevice interface {
	ParallelQueues()
}

// Attacher is implemented by devices that work on their queues from outside
// Notify, at the host's initiative, and so need their transport before the
// driver first kicks them.
type Attacher interface {
	Attach(t *Transport)
}

// NewTransport attaches dev to an MMIO window. raise interrupts the guest for
// queue q, with the lock held.
func NewTransport(dev Device, mem Memory, raise func(q int)) *Transport {
	t := &Transport{dev: dev, mem: mem, raise: raise, queues: make([]Queue, dev.NumQueues())}
	if _, ok := dev.(ParallelDevice); ok {
		t.queueMu = make([]sync.Mutex, len(t.queues))
	}
	if a, ok := dev.(Attacher); ok {
		a.Attach(t)
	}
	return t
}

// lock takes the whole transport.
func (t *Transport) lock() {
	t.mu.Lock()
	for i := range t.queueMu {
		t.queueMu[i].Lock()
	}
}

func (t *Transport) unlock() {
	for i := range t.queueMu {
		t.queueMu[i].Unlock()
	}
	t.mu.Unlock()
}

// queueLock is the lock that work on queue q takes.
func (t *Transport) queueLock(q int) *sync.Mutex {
	if q >= 0 && q < len(t.queueMu) {
		return &t.queueMu[q]
	}
	return &t.mu
}

// DoQueue is Do for work on queue q alone, which for a ParallelDevice holds
// up no other queue.
func (t *Transport) DoQueue(q int, f func()) bool {
	mu := t.queueLock(q)
	mu.Lock()
	defer mu.Unlock()
	if t.closed {
		return false
	}
	f()
	return true
}

// DriverFeatures returns the feature bits the driver accepted. The lock must
// be held.
func (t *Transport) DriverFeatures() uint64 { return t.drvFeatures }

func (t *Transport) Device() Device { return t.dev }
func (t *Transport) Memory() Memory { return t.mem }

// Do runs f with the transport locked, so f may use Queue, Memory and
// Interrupt. It does nothing once the transport is closed, and reports whether
// f ran.
func (t *Transport) Do(f func()) bool {
	t.lock()
	defer t.unlock()
	if t.closed {
		return false
	}
	f()
	return true
}

// Close stops all further work through Do. It waits for work in progress, so
// once it returns nothing reaches guest memory through this transport.
func (t *Transport) Close() {
	t.lock()
	t.closed = true
	t.unlock()
}

// Queue returns queue i, or nil if the driver has not made it ready. The
// lock must be held.
func (t *Transport) Queue(i int) *Queue {
	if i < 0 || i >= len(t.queues) || !t.queues[i].ready() {
		return nil
	}
	return &t.queues[i]
}

// Interrupt reports used buffers to the driver, unless it asked for no
// interrupts on queue q, or, with EVENT_IDX, none yet. The lock must be
// held.
func (t *Transport) Interrupt(q int) {
	if qu := t.Queue(q); qu != nil && !qu.needInterrupt(t.mem) {
		return
	}
	t.intStatus.Or(1)
	t.raise(q)
}

// offered is the half of the offered features the driver selected. The lock
// must be held, as for the rest of what registers do.
func (t *Transport) offered() uint64 {
	if t.devFeatureSel > 1 {
		return 0
	}
	return (t.dev.Features() | FeatRingEventIdx) >> (32 * t.devFeatureSel) & 0xffffffff
}

// accept sets the half of the driver's features it selected.
func (t *Transport) accept(v uint32) {
	switch t.drvFeatureSel {
	case 0:
		t.drvFeatures = t.drvFeatures&^0xffffffff | uint64(v)
	case 1:
		t.drvFeatures = t.drvFeatures&0xffffffff | uint64(v)<<32
	}
}

func (t *Transport) enable(q *Queue, ready bool) {
	q.Ready = ready
	q.eventIdx = t.drvFeatures&FeatRingEventIdx != 0
}

// notify serves the driver's kick of queue q, with its lock, and returns what
// a Deferrer left to do now that it is released.
func (t *Transport) notify(q int) (after func()) {
	if q < 0 || q >= len(t.queues) {
		return nil
	}
	mu := t.queueLock(q)
	mu.Lock()
	defer mu.Unlock()
	if !t.queues[q].ready() {
		return nil
	}
	if d, ok := t.dev.(Deferrer); ok {
		return d.NotifyDeferred(t, q)
	}
	t.dev.Notify(t, q)
	return nil
}

// Driven reports whether a driver has ever finished setting the device up.
func (t *Transport) Driven() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.driven
}

func (t *Transport) setStatus(v uint32) {
	t.status = v
	if v&statusDriverOK != 0 {
		t.driven = true
	}
	if v == 0 {
		t.reset()
	}
}

// MMIO register offsets (virtio-mmio version 2).
const (
	regMagic         = 0x000
	regVersion       = 0x004
	regDeviceID      = 0x008
	regVendorID      = 0x00c
	regDevFeatures   = 0x010
	regDevFeatSel    = 0x014
	regDrvFeatures   = 0x020
	regDrvFeatSel    = 0x024
	regQueueSel      = 0x030
	regQueueNumMax   = 0x034
	regQueueNum      = 0x038
	regQueueReady    = 0x044
	regQueueNotify   = 0x050
	regIntStatus     = 0x060
	regIntAck        = 0x064
	regStatus        = 0x070
	regQueueDescLo   = 0x080
	regQueueDescHi   = 0x084
	regQueueDriverLo = 0x090
	regQueueDriverHi = 0x094
	regQueueDeviceLo = 0x0a0
	regQueueDeviceHi = 0x0a4
	regSHMLenLo      = 0x0b0
	regSHMLenHi      = 0x0b4
	regSHMBaseLo     = 0x0b8
	regSHMBaseHi     = 0x0bc
	regConfigGen     = 0x0fc
	regConfig        = 0x100
)

// configBytes is size bytes of cfg at off, as a little-endian number.
func configBytes(cfg []byte, off uint64, size int) (val uint64) {
	for i := 0; i < size && off+uint64(i) < uint64(len(cfg)); i++ {
		val |= uint64(cfg[off+uint64(i)]) << (8 * i)
	}
	return val
}

func (t *Transport) selected() *Queue {
	if int(t.queueSel) < len(t.queues) {
		return &t.queues[t.queueSel]
	}
	return nil
}

// Read serves a guest read of size bytes at offset off in the window.
func (t *Transport) Read(off uint64, size int) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if off >= regConfig {
		return configBytes(t.dev.Config(), off-regConfig, size)
	}
	switch off {
	case regMagic:
		return 0x74726976 // "virt"
	case regVersion:
		return 2
	case regDeviceID:
		return uint64(t.dev.DeviceID())
	case regVendorID:
		return 0x57485052 // "RPHW"
	case regDevFeatures:
		return t.offered()
	case regQueueNumMax:
		if t.selected() != nil {
			return MaxQueueSize
		}
	case regQueueReady:
		if q := t.selected(); q != nil && q.Ready {
			return 1
		}
	case regIntStatus:
		return uint64(t.intStatus.Load())
	case regStatus:
		return uint64(t.status)
	case regSHMLenLo, regSHMLenHi, regSHMBaseLo, regSHMBaseHi:
		// No device has shared memory regions. A missing region reads as
		// length -1; with 0, a kernel built with FUSE_DAX tries to reserve
		// it, fails, and gives up on the virtio-fs device.
		return 0xffffffff
	case regConfigGen:
		return 0
	}
	return 0
}

// Write serves a guest write of size bytes at offset off in the window.
func (t *Transport) Write(off uint64, size int, val uint64) {
	if off == regQueueNotify {
		if after := t.notify(int(uint32(val))); after != nil {
			after()
		}
		return
	}
	t.lock()
	defer t.unlock()
	v32 := uint32(val)
	setLow := func(p *uint64) { *p = *p&^0xffffffff | uint64(v32) }
	setHigh := func(p *uint64) { *p = *p&0xffffffff | uint64(v32)<<32 }
	q := t.selected()
	switch off {
	case regDevFeatSel:
		t.devFeatureSel = v32
	case regDrvFeatures:
		t.accept(v32)
	case regDrvFeatSel:
		t.drvFeatureSel = v32
	case regQueueSel:
		t.queueSel = v32
	case regQueueNum:
		if q != nil {
			q.Size = v32
		}
	case regQueueReady:
		if q != nil {
			t.enable(q, v32&1 != 0)
		}
	case regIntAck:
		t.intStatus.And(^v32)
	case regStatus:
		t.setStatus(v32)
	case regQueueDescLo, regQueueDescHi, regQueueDriverLo, regQueueDriverHi, regQueueDeviceLo, regQueueDeviceHi:
		if q == nil {
			return
		}
		p := &q.Desc
		switch off &^ 4 {
		case regQueueDriverLo:
			p = &q.Avail
		case regQueueDeviceLo:
			p = &q.Used
		}
		if off&4 == 0 {
			setLow(p)
		} else {
			setHigh(p)
		}
	}
}

func (t *Transport) reset() {
	t.devFeatureSel, t.drvFeatureSel, t.drvFeatures = 0, 0, 0
	t.intStatus.Store(0)
	t.queueSel = 0
	clear(t.queues)
	t.dev.Reset()
}
