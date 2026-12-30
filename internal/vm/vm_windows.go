//go:build windows

// Package vm runs one Linux guest on the Windows Hypervisor Platform: one or
// more vCPUs, guest RAM from address 0 up to the device windows and on from
// 4 GiB, a serial port for the kernel console, an emulated I/O APIC, and
// virtio devices on a PCI bus.
//
// Each vCPU runs on an OS thread of its own and serves the register accesses
// it makes on that thread. Plain movs to and from device registers, which is
// all Linux uses, are decoded here; WinHvEmulation.dll decodes anything else.
// The boot processor starts the others itself, through the hypervisor's local
// APIC emulation, which also carries their interprocessor interrupts. Devices may also work from goroutines of their
// own, through virtio.Transport.Do, and raise interrupts from there:
// WHvRequestInterrupt wakes a vCPU even while the hypervisor holds it halted,
// which it does without exiting to us when the guest idles.
//
// The guest stops by writing the FADT's reset register, or its sleep control
// register to power off.
package vm

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/hostcheck"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/whp"
)

// MaxCPUs is the most vCPUs a guest can have: runwhp's kernel is built for at
// most 64.
const MaxCPUs = 64

// MaxMemory is the most guest RAM runwhp gives a guest: this machine's
// physical memory, in whole 2 MiB pages.
func MaxMemory() uint64 {
	phys, err := whp.PhysicalMemory()
	if err != nil {
		return LowMemoryEnd
	}
	return phys &^ (2<<20 - 1)
}

// Config describes a guest.
type Config struct {
	Kernel *boot.Kernel
	// Initrd is the initramfs, in parts, one after another.
	Initrd  [][]byte
	Cmdline string
	Memory  uint64 // guest RAM in bytes
	// CPUs is the number of vCPUs, at most MaxCPUs. Zero means one.
	CPUs int
	// Affinity, if set, are the host CPUs the vCPUs run on, numbered as
	// HostCPUs counts them: each vCPU on any of them.
	Affinity []int
	// GiveWay has the guest give way to others while it keeps the host's
	// processors busy, once Probe.BootDone says it has booted: see yielder.
	GiveWay bool

	// Devices are the functions of the guest's PCI bus, in order.
	Devices []virtio.Device

	// Doorbell, if set, is called as the guest writes 32 bits, v, to
	// DoorbellPort, on the vCPU's thread: the guest goes on once it returns,
	// so what it writes to the guest's memory, mem, is there by then. Several
	// vCPUs may ring at once.
	Doorbell func(mem virtio.Memory, v uint32)

	// Probe, if set, reports on the guest while it runs.
	Probe *Probe

	// ConsoleLine receives the kernel console (COM1) a line at a time.
	ConsoleLine func(line string)
	// Stopped, if set, is called once the guest has stopped, before the
	// devices drain: whatever holds up a device's writes to the host
	// should stop holding them up then.
	Stopped func()
	// Release, if set, is given what frees the host's resources the
	// machine held, its partition, vCPUs and memory, once the guest has
	// run and its devices have drained, to call when it likes: freeing
	// them takes milliseconds, which the caller can spend on its own
	// clean-up. Until it has been called, Run waits before making another
	// machine, as a process can have one at a time; WaitReleased waits for
	// it too. Without Release, Run frees them before it returns.
	Release func(free func())
	// Logf receives VMM diagnostics. nil discards them.
	Logf func(format string, a ...any)
}

// releasing is held from when Run hands its machine's resources to
// Config.Release until they are freed.
var releasing sync.Mutex

// WaitReleased waits until the resources Run handed to Config.Release have
// been freed.
func WaitReleased() {
	releasing.Lock()
	releasing.Unlock()
}

// drainer is implemented by devices that work outside the vCPU threads.
// Drain is called once the guest has stopped. It waits until the device has
// finished with guest memory, or until ctx is done, and reports whether it
// finished.
type drainer interface {
	Drain(ctx context.Context) bool
}

// Result says how the guest stopped.
type Result struct {
	// Reset is true when the guest asked to be reset, which is how a
	// runwhp guest shuts down.
	Reset  bool
	Reason string
	// Stats is a human-readable summary of exits and device activity.
	Stats []string
	// BootFaults lists the chunks of guest RAM, by guest physical address,
	// that the loader or the guest first touched before Probe.BootDone, or
	// before it stopped, in the order they did, but for those a Plan's
	// Prefault mapped first: with them, the next Prefault for a boot of the
	// same kernel, initramfs, memory and vCPUs.
	BootFaults []uint64
	// BootUnwritten lists the chunks a Plan's Prefault mapped that the guest
	// had not written when Probe.BootDone came: those the next Prefault can
	// do without.
	BootUnwritten []uint64
	// RegionFaults lists, for each region Prepared.MapRegion placed, in
	// that order, the chunks of it, by offset, that the guest mapped before
	// Probe.BootDone, in the order it did: what the next boot can map
	// ahead.
	RegionFaults [][]uint64
}

type machine struct {
	cfg  Config
	part *whp.Partition
	mem  *guestMemory
	// starter starts the vCPUs but the first; nil if the hypervisor does.
	starter   *starter
	holdStart time.Duration
	ioapic    *ioapic
	pci       *pciBus
	cpus      []*vcpu
	stop      *stopper
	pins      pinning

	regions []*region // read-only memory past RAM, from Prepared.MapRegion
	// shared is the memory the guest shares with other processes, from
	// MapShared, and sharedBase the first address it may have.
	shared     atomic.Pointer[sharedRegion]
	sharedBase uint64

	// devMu guards virtio, the transports of every function the bus has
	// had, those it took off it included, and draining, set as the guest
	// stops: from then on it takes no more.
	devMu    sync.Mutex
	virtio   []*virtio.Transport
	draining bool

	// portMu serializes port I/O from all vCPUs: the serial port, the CMOS
	// clock's index register and the reset register.
	portMu   sync.Mutex
	uart     *uart
	rtcIndex byte
}

// vcpu is one virtual processor. Its counters belong to the thread that runs
// it until its loop has returned.
type vcpu struct {
	m     *machine
	index uint32
	emu   *whp.Emulator

	exits     map[uint32]int
	exitTicks map[uint32]int64 // performance-counter ticks spent handling each kind
	// longest is the exit that took longest to handle: its ticks, kind and
	// the address it touched, so that a guest that stalls on a device says
	// which.
	longest struct {
		ticks int64
		kind  uint32
		gpa   uint64
	}
	// live is what Probe.CPUs reads while the guest runs: how many exits
	// the vCPU has had, and the one it is handling, if it is.
	live struct {
		exits  atomic.Uint64
		exitAt atomic.Int64 // the ticks when it began, or 0
		kind   atomic.Uint32
		addr   atomic.Uint64
	}
	ioPorts      map[uint16]int
	mmioCount    int
	mmioOps      map[uint16]int // opcodes of the instructions the emulator ran
	unknownPages map[uint64]bool
	codePages    map[uint64]uint64 // see instruction

	// Scratch space for fastMmio, so that an exit allocates nothing.
	regNames  [2]uint32
	regValues [2]whp.RegValue
	mmioData  [8]byte

	lastFault    [2]uint64 // gpa and rip of the last memory fault
	faultRepeats int
}

// on names the vCPU in messages when there is more than one.
func (v *vcpu) on() string {
	if len(v.m.cpus) == 1 {
		return ""
	}
	return fmt.Sprintf(" on CPU %d", v.index)
}

func (m *machine) logf(format string, a ...any) {
	if m.cfg.Logf != nil {
		m.cfg.Logf(format, a...)
	}
}

// Plan is what Prepare makes a machine ready with.
type Plan struct {
	Memory uint64 // guest RAM in bytes, which the guest boots with
	// Hotplug is the size of a region for a virtio-mem device to plug
	// memory into, from HotplugBase(Memory), a multiple of HotplugAlign,
	// or 0 for none.
	Hotplug uint64
	// CPUs is the number of vCPUs, at most MaxCPUs. Zero means one.
	CPUs int
	// Prefault lists chunks of guest RAM, by guest physical address, to
	// map before the loader or the guest touches them, in the order they
	// are likely to: those an earlier boot mapped, from Result.BootFaults.
	// They are mapped on a goroutine of their own, as the machine is made
	// ready and the guest boots, one after another, as the host maps them
	// no faster at once.
	Prefault []uint64
	Logf     func(format string, a ...any)
	// HoldStart is how much longer than it takes a vCPU to begin the one
	// that started it is held, some 100 us at most: for a guest that looks
	// for it at once, and then only now and then.
	HoldStart time.Duration
}

// Prepared is a machine made ready for its guest but for what depends on
// the guest's devices and initramfs: its partition, memory and vCPUs, and,
// once PlaceKernel is called, its kernel in its memory. A caller can make
// one while it does other work on the host, which it would otherwise wait
// for, and then Run it.
type Prepared struct {
	m            *machine
	plan         Plan
	low, high    uint64
	kernel       *boot.Kernel // placed, with layout
	layout       boot.Layout
	held         []func() // what free frees, in the reverse order
	afterDelete  []func() // what is freed once the partition is deleted
	freeMemory   bool
	stopPrefault chan struct{}  // closed as the machine is freed
	prefaulting  sync.WaitGroup // the prefaults stopPrefault stops
	ran          bool           // Run or Close was called
}

// Prepare makes a machine ready for a guest, as Run would, on the calling
// goroutine's thread or any other. What it holds of the host is freed by
// Run, or by Close if Run is not called. A process can have one machine at
// a time: Prepare waits for the last one's resources to be released.
func Prepare(plan Plan) (_ *Prepared, err error) {
	if plan.CPUs == 0 {
		plan.CPUs = 1
	}
	if plan.CPUs < 0 || plan.CPUs > MaxCPUs {
		return nil, fmt.Errorf("%d vCPUs requested; between 1 and %d are possible", plan.CPUs, MaxCPUs)
	}
	if maxMem := MaxMemory(); plan.Memory > maxMem || plan.Memory%(2<<20) != 0 {
		return nil, fmt.Errorf("guest memory must be a multiple of 2 MiB and at most %d MiB", maxMem>>20)
	}
	if plan.Hotplug%HotplugAlign != 0 {
		return nil, fmt.Errorf("a hot-plug region of %d MiB is not a whole number of GiB", plan.Hotplug>>20)
	}
	if !whp.Present() {
		return nil, fmt.Errorf("the Windows Hypervisor Platform is not available; enable the \"Windows Hypervisor Platform\" feature")
	}
	WaitReleased() // the last machine's
	boottrace.Mark("vm prepare")
	p := &Prepared{plan: plan, m: &machine{holdStart: plan.HoldStart, cfg: Config{CPUs: plan.CPUs, Memory: plan.Memory, Logf: plan.Logf}}, freeMemory: true}
	defer func() {
		if err != nil {
			p.ran = true
			p.free()
		}
	}()
	m := p.m

	// The memory is freed as the partition is deleted, on a goroutine of
	// its own: at 8 GiB, each takes several ms, and the two together 17
	// rather than 21. The guest's vCPUs are gone by then, as before a
	// process's memory is freed at its exit.
	p.low, p.high = splitMemory(plan.Memory)
	span := p.low
	if p.high > 0 {
		span = boot.HighMemoryBase + p.high
	}
	if plan.Hotplug > 0 {
		span = HotplugBase(plan.Memory) + plan.Hotplug
	}
	m.sharedBase = HotplugBase(plan.Memory) + plan.Hotplug
	host, mem, err := whp.ReserveMemory(span)
	if err != nil {
		return nil, err
	}
	// What either returns is logged, and each is timed for RUNWHP_TRACE=boot:
	// a runwhp hung once in ExitProcess after both, cause unknown.
	var deleted sync.WaitGroup
	p.held = append(p.held, func() {
		if p.freeMemory {
			end := boottrace.Span("vm memory freed")
			if err := whp.FreeMemory(host); err != nil {
				m.logf("%v", err)
			}
			end()
		}
		deleted.Wait()
	})

	part, err := whp.CreatePartition()
	if err != nil {
		return nil, hostcheck.Explain(err)
	}
	p.held = append(p.held, func() {
		deleted.Go(func() {
			end := boottrace.Span("vm partition deleted")
			if err := part.Close(); err != nil {
				m.logf("%v", err)
			}
			end()
			// Behind: the next machine need not wait on them.
			if r := m.shared.Load(); r != nil {
				p.afterDelete = append(p.afterDelete, func() { r.mem.Close() })
			}
			if len(p.afterDelete) > 0 {
				go func() {
					for _, f := range p.afterDelete {
						f()
					}
				}()
			}
		})
	})
	m.part = part
	if err := m.configure(); err != nil {
		return nil, err
	}
	boottrace.Mark("vm partition set up")
	// Nothing is committed or mapped yet: each chunk is, the first time
	// the loader, a device or the guest touches it, or as it is prefaulted.
	var plug uint64
	if plan.Hotplug > 0 {
		plug = HotplugBase(plan.Memory)
	}
	m.mem = newGuestMemory(mem, p.low, p.high, plug, plan.Hotplug, &hostBacking{part: part, base: host})
	p.prefault(plan.Prefault, "vm prefault")
	m.mem.record(true)

	for i := range plan.CPUs {
		if err := part.CreateVP(uint32(i)); err != nil {
			return nil, err
		}
		p.held = append(p.held, func() {
			if err := part.DeleteVP(uint32(i)); err != nil {
				m.logf("%v", err)
			}
		})
		m.cpus = append(m.cpus, &vcpu{m: m, index: uint32(i),
			exits: map[uint32]int{}, exitTicks: map[uint32]int64{}, ioPorts: map[uint16]int{}, mmioOps: map[uint16]int{},
			unknownPages: map[uint64]bool{}})
	}
	for _, v := range m.cpus {
		if v.emu, err = whp.NewEmulator(part, v.index, v.mmio); err != nil {
			return nil, err
		}
		p.held = append(p.held, v.emu.Close)
	}
	boottrace.Mark("vm vcpus created")
	return p, nil
}

// PlaceKernel copies k into the machine's memory, the larger part of what
// the loader writes, before Run, which must then be given k. It may be
// called from any goroutine, but not with Run.
func (p *Prepared) PlaceKernel(k *boot.Kernel) error {
	if p.ran || p.kernel != nil {
		return errors.New("the machine has its kernel, or has run")
	}
	if p.plan.Memory < k.MinMemory()+(16<<20) {
		return fmt.Errorf("%d MiB of guest memory is too little for this kernel", p.plan.Memory>>20)
	}
	layout, err := boot.PlaceKernel(p.m.mem, p.low, k)
	if err != nil {
		return err
	}
	p.kernel, p.layout = k, layout
	boottrace.Mark("vm kernel placed")
	return nil
}

// DoorbellPort is the I/O port Config.Doorbell hears.
const DoorbellPort = 0x5250

// Reserve keeps the last n bytes of the guest's low RAM, whole chunks, from
// its kernel, for the guest and the host to share, and returns where they
// are. It is called before Run, once, after PlaceKernel.
func (p *Prepared) Reserve(n uint64) (gpa uint64, err error) {
	if p.ran || p.kernel == nil || p.layout.Reserved != 0 {
		return 0, errors.New("the machine has no kernel yet, has run, or has memory reserved")
	}
	if n == 0 || n%ChunkSize != 0 || n > p.low/4 || p.low < n+p.kernel.MinMemory()+(16<<20) {
		return 0, fmt.Errorf("%d MiB cannot be reserved of the guest's %d", n>>20, p.low>>20)
	}
	p.layout.Reserved = n
	return p.low - n, nil
}

// Prefault maps the chunks of guest RAM at addrs ahead of the guest, behind
// the caller, as Plan.Prefault does: for the chunks a boot faults on
// besides, because of what the machine was prepared without, such as its
// devices.
func (p *Prepared) Prefault(addrs []uint64) {
	if !p.ran {
		p.prefault(addrs, "vm prefault more")
	}
}

func (p *Prepared) prefault(addrs []uint64, trace string) {
	if len(addrs) == 0 {
		return
	}
	if p.stopPrefault == nil {
		p.stopPrefault = make(chan struct{})
		// Before the memory goes.
		p.held = append(p.held, func() {
			close(p.stopPrefault)
			p.prefaulting.Wait()
		})
	}
	addrs = slices.Clone(addrs)
	p.prefaulting.Go(func() {
		defer boottrace.Span(trace)()
		p.m.mem.prefault(addrs, p.stopPrefault)
	})
}

// free frees what the machine holds of the host, in the reverse of the
// order it was taken.
func (p *Prepared) free() {
	for i := len(p.held) - 1; i >= 0; i-- {
		p.held[i]()
	}
	p.held = nil
	boottrace.Mark("vm released")
}

// Close frees what a machine that Run was not called on holds of the host.
func (p *Prepared) Close() {
	if p != nil && !p.ran {
		p.ran = true
		p.free()
	}
}

// Run boots the guest and runs it until it resets, halts for good, faults,
// or ctx is canceled. The boot processor occupies the calling goroutine's OS
// thread; the others get threads of their own.
func Run(ctx context.Context, cfg Config) (Result, error) {
	p, err := Prepare(Plan{Memory: cfg.Memory, CPUs: cfg.CPUs, Logf: cfg.Logf})
	if err != nil {
		return Result{}, err
	}
	defer p.Close() // should Run not take it
	return p.Run(ctx, cfg)
}

// Run boots the guest on the machine as vm.Run does. cfg's memory and CPUs
// must be the plan's, and its kernel the plan's if the plan had one.
func (p *Prepared) Run(ctx context.Context, cfg Config) (Result, error) {
	start := time.Now()
	var result Result
	since := func() string { return fmt.Sprintf("%4d ms", time.Since(start).Milliseconds()) }
	if p.ran {
		return result, errors.New("a prepared machine runs once")
	}
	p.ran = true
	if cfg.CPUs == 0 {
		cfg.CPUs = 1
	}

	// What the machine holds of the host is freed as Run returns, or, once
	// the guest has run, through cfg.Release.
	ran := false
	defer func() {
		if !ran || cfg.Release == nil {
			p.free()
			return
		}
		releasing.Lock()
		cfg.Release(func() {
			defer releasing.Unlock()
			p.free()
		})
	}()
	switch {
	case cfg.Memory != p.plan.Memory || cfg.CPUs != p.plan.CPUs:
		return result, fmt.Errorf("the machine was prepared for %d MiB and %d vCPUs, not %d MiB and %d", p.plan.Memory>>20, p.plan.CPUs, cfg.Memory>>20, cfg.CPUs)
	case p.kernel != nil && cfg.Kernel != p.kernel:
		return result, errors.New("the machine has another kernel in its memory")
	}
	if cfg.Memory < cfg.Kernel.MinMemory()+boot.InitrdSize(cfg.Initrd)+(16<<20) {
		return result, fmt.Errorf("%d MiB of guest memory is too little for this kernel and initramfs", cfg.Memory>>20)
	}
	if most := MaxDevices(cfg.CPUs); len(cfg.Devices) > most {
		return result, fmt.Errorf("%d virtio devices requested; at most %d fit", len(cfg.Devices), most)
	}
	affs, err := affinities(cfg.Affinity, groupSizes(), len(p.m.cpus))
	if err != nil {
		return result, err
	}
	var tscHz, apicHz uint64
	whp.Capability(whp.CapProcessorClockFreq, unsafe.Pointer(&tscHz), 8)
	whp.Capability(whp.CapInterruptClockFreq, unsafe.Pointer(&apicHz), 8)

	// The boot processor must run on one OS thread for its whole life.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	boottrace.Mark("vm run")

	m := p.m
	m.cfg = cfg
	m.pins = pinning{affs: affs, threads: make([]pinnedThread, len(m.cpus))}
	part := m.part
	low, high := p.low, p.high
	m.ioapic = newIOAPIC(part.RequestInterrupt, m.logf)
	m.uart = newUART(func() { m.ioapic.pulse(uartIRQ) }, cfg.ConsoleLine)
	devices := []boot.Device{{Name: "COM1", HID: "PNP0501", IOBase: uartBase, IOLen: 8, GSI: uartIRQ}}
	// The guest reads configuration space by itself: only its writes exit.
	// They set up the bus, and are few. All of it is mapped, so that a
	// function added while the guest runs is there as soon as its page is
	// written.
	size := uint64(boot.ECAMSize)
	configAt, config, err := whp.ReserveMemory(size)
	if err != nil {
		return result, err
	}
	p.held = append(p.held, func() {
		if err := whp.FreeMemory(configAt); err != nil {
			m.logf("%v", err)
		}
	})
	if err := whp.CommitMemory(configAt, size); err != nil {
		return result, err
	}
	m.pci = newPCIBus(cfg.Devices, m, config, cfg.Kernel.IsPVH(), part.RequestInterrupt, m.logf)
	if err := part.MapGpa(configAt, pciECAM, size, whp.MapRead); err != nil {
		return result, err
	}
	for _, f := range m.pci.functions() {
		m.virtio = append(m.virtio, f.Transport())
	}
	devices = append(devices, boot.Device{Name: "PCI0", HID: boot.PCIRoot, MMIOBase: pciBARs, MMIOLen: pciECAM - pciBARs})

	if cfg.Probe != nil {
		// Detached before the VPs and the partition go.
		cfg.Probe.attach(m)
		defer cfg.Probe.attach(nil) // before the resources are freed, by Run or not
	}
	apicIDs, err := m.prepareCPUs(tscHz, apicHz)
	if err != nil {
		return result, err
	}
	layout := p.layout
	if p.kernel == nil {
		if layout, err = boot.PlaceKernel(m.mem, low, cfg.Kernel); err != nil {
			return result, err
		}
	}
	if layout, err = boot.LoadPlaced(m.mem, low, high, layout, cfg.Kernel, cfg.Initrd, cfg.Cmdline, devices, apicIDs); err != nil {
		return result, err
	}
	boottrace.Mark("vm kernel loaded")
	if err := m.setBootRegisters(layout); err != nil {
		return result, err
	}
	m.logf("%s  ready: %d MiB RAM, %d vCPUs, kernel %s, initramfs %d KiB, %d virtio devices, tsc %d MHz, apic %d MHz",
		since(), cfg.Memory>>20, cfg.CPUs, cfg.Kernel.Version, boot.InitrdSize(cfg.Initrd)>>10, len(cfg.Devices), tscHz/1e6, apicHz/1e6)
	// The initramfs is in guest memory now; the host's copy, init's
	// program among it, need not last as long as the machine.
	cfg.Initrd, m.cfg.Initrd = nil, nil

	m.stop = newStopper(cfg.CPUs)
	var loops sync.WaitGroup
	loops.Add(len(m.cpus))
	for _, v := range m.cpus[1:] {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			defer loops.Done()
			// The thread's own affinity again, before it is unlocked.
			defer m.pins.pin(int(v.index), m.logf)()
			v.loop()
		}()
	}
	stopped := make(chan struct{})
	go func() {
		loops.Wait()
		close(stopped)
	}()
	var canceling sync.WaitGroup
	canceling.Go(func() { m.cancelOnStop(ctx, stopped) })
	boottrace.Mark("vm vcpus run")
	unpin := m.pins.pin(0, m.logf)
	m.cpus[0].loop()
	unpin()
	loops.Done()
	<-stopped
	// A cancel once the partition is deleted writes to memory Windows has
	// freed, which damages the process's heap: see TestTeardownHeap.
	canceling.Wait()
	ran = true
	boottrace.Mark("vm stopped")

	result.Reason, result.Reset, err = m.stop.outcome()
	m.portMu.Lock()
	m.uart.flush()
	m.portMu.Unlock()
	m.logf("%s  stopped: %s", since(), result.Reason)
	if cfg.Stopped != nil {
		cfg.Stopped()
	}
	if !m.drain(ctx) {
		// A device is still reading guest memory, most likely blocked
		// writing to the host. The process is about to exit; leaving the
		// memory allocated is safer than freeing it under the device.
		p.freeMemory = false
		m.logf("devices still busy; guest memory left allocated")
	} else {
		m.logf("%s  devices drained", since())
	}
	boottrace.Mark("vm drained")
	result.Stats = m.stats()
	result.BootFaults = m.mem.record(false)
	result.BootUnwritten = m.mem.unwrittenChunks()
	for _, r := range m.regions {
		result.RegionFaults = append(result.RegionFaults, r.bootFaulted())
	}
	if ts := m.transports(); err == nil && ctx.Err() == nil && len(ts) > 0 && !slices.ContainsFunc(ts, (*virtio.Transport).Driven) {
		err = fmt.Errorf("the guest stopped (%s) with no driver for its devices: its kernel needs CONFIG_VIRTIO_PCI, CONFIG_PCI_MSI and CONFIG_PCI_MMCONFIG built in", result.Reason)
		if layout.StartInfo != 0 { // FreeBSD's, which has them
			err = fmt.Errorf("the guest's kernel stopped (%s) before it looked for its devices", result.Reason)
		}
	}
	return result, err
}

// Probe reports what a running guest uses, from any goroutine.
type Probe struct {
	mu sync.Mutex
	m  *machine
	// removed, set with OnRemoved, is told of each device RemoveDevice
	// takes off the bus.
	removed func(PCIAddress)
	// yielding says yield runs, and keep that the guest is not to give way.
	yielding bool
	keep     atomic.Bool
}

// OnRemoved has f told of each device RemoveDevice takes off the bus, as
// soon as the guest can no longer find it there. f must not block.
func (p *Probe) OnRemoved(f func(PCIAddress)) {
	p.mu.Lock()
	p.removed = f
	p.mu.Unlock()
}

// Usage is what a guest has used of the host.
type Usage struct {
	// CPUTime is how long its vCPUs have run, all together.
	CPUTime time.Duration
	// Committed is the guest RAM committed to it now, and Peak the most
	// there has been.
	Committed, Peak uint64
}

func (p *Probe) attach(m *machine) {
	p.mu.Lock()
	p.m = m
	p.mu.Unlock()
}

// Stop stops the guest, as if it had reset itself: init says when it has
// nothing left to do, which spares the guest the kernel's own way there.
func (p *Probe) Stop(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m != nil {
		p.m.stop.stop(reason, true, nil)
	}
}

// FreeSlots is how many more devices AddDevice can put on the running
// guest's bus: 0 if it does not run.
func (p *Probe) FreeSlots() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.m
	if m == nil {
		return 0
	}
	m.devMu.Lock()
	defer m.devMu.Unlock()
	if m.draining {
		return 0
	}
	return min(m.pci.freeSlots(), max(MaxDevices(m.cfg.CPUs)-len(m.pci.functions()), 0))
}

// AddDevice puts d on the running guest's PCI bus, as function 0 of a slot
// of its own, where the guest finds it as it rescans the bus.
func (p *Probe) AddDevice(d virtio.Device) (PCIAddress, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.m
	if m == nil {
		return PCIAddress{}, errors.New("the guest is not running")
	}
	m.devMu.Lock()
	defer m.devMu.Unlock()
	if m.draining {
		return PCIAddress{}, errors.New("the guest has stopped")
	}
	if n, most := len(m.pci.functions()), MaxDevices(m.cfg.CPUs); n >= most {
		return PCIAddress{}, fmt.Errorf("the guest has %d virtio devices, as many as %d vCPUs can take", n, m.cfg.CPUs)
	}
	f, a, err := m.pci.add(d)
	if err != nil {
		return PCIAddress{}, err
	}
	m.virtio = append(m.virtio, f.Transport())
	return a, nil
}

// RemoveDevice takes the device at a off the running guest's bus, once the
// guest has let go of it: it waits for the device's work outside the vCPUs
// to finish, then closes its transport, so nothing more reaches guest
// memory through it.
func (p *Probe) RemoveDevice(a PCIAddress) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.m
	if m == nil {
		return errors.New("the guest is not running")
	}
	m.devMu.Lock()
	if m.draining {
		m.devMu.Unlock()
		return nil // its drain closes it
	}
	f, err := m.pci.retire(a)
	m.devMu.Unlock()
	if err != nil {
		return err
	}
	if p.removed != nil {
		p.removed(a)
	}
	t := f.Transport()
	if d, ok := t.Device().(drainer); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !d.Drain(ctx) {
			m.logf("the device at %s took over 5 s to drain", a)
		}
	}
	t.Close()
	return nil
}

// Address is where d lies on the running guest's bus.
func (p *Probe) Address(d virtio.Device) (PCIAddress, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		return PCIAddress{}, false
	}
	v := p.m.pci.view.Load()
	for i, f := range v.functions {
		if f != nil && f.Transport().Device() == d {
			return addressOf(i), true
		}
	}
	return PCIAddress{}, false
}

// BootDone says the guest has booted: the chunks it touches from now on are
// not Result.BootFaults, and those prefaulted that it has not written yet
// are Result.BootUnwritten.
func (p *Probe) BootDone() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m != nil {
		p.m.mem.bootDone()
		for _, r := range p.m.regions {
			r.bootDone()
		}
		if p.m.cfg.GiveWay && !p.yielding {
			p.yielding = true
			go p.yield(p.m)
		}
	}
}

// yield has m's guest give way while it is busy, until it stops.
func (p *Probe) yield(m *machine) {
	var y yielder
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
		case <-m.stop.Done():
			return
		}
		u, ok := p.Usage()
		if !ok {
			return
		}
		low, next := y.sample(time.Now(), u.CPUTime)
		if err := m.pins.setLow(low && !p.keep.Load()); err != nil {
			m.logf("the guest's priority: %v", err)
			return
		}
		timer.Reset(next)
	}
}

// KeepPriority has the guest give way no more, as others now wait for what
// it does.
func (p *Probe) KeepPriority() { p.keep.Store(true) }

// CPUs describes each vCPU while the guest runs, for a guest that seems
// stuck: the exits it has had, the processor time it has had, and the exit
// it is handling, if it is, and for how long.
func (p *Probe) CPUs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		return nil
	}
	now, perSecond := whp.Ticks(), float64(whp.TicksPerSecond())
	var out []string
	for _, v := range p.m.cpus {
		s := fmt.Sprintf("CPU %d: %d exits", v.index, v.live.exits.Load())
		if total, _, err := p.m.part.VPRuntime(v.index); err == nil {
			s += fmt.Sprintf(", %s run", total.Round(time.Millisecond))
		}
		if at := v.live.exitAt.Load(); at != 0 {
			s += fmt.Sprintf(", in a %s exit at %#x for %.1f ms", exitName(v.live.kind.Load()), v.live.addr.Load(), float64(now-at)/perSecond*1e3)
		}
		out = append(out, s)
	}
	return out
}

// LongExits describes the exits a vCPU has been handling for longer than d.
func (p *Probe) LongExits(d time.Duration) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		return nil
	}
	now, least := whp.Ticks(), int64(d.Seconds()*float64(whp.TicksPerSecond()))
	var out []string
	for _, v := range p.m.cpus {
		if at := v.live.exitAt.Load(); at != 0 && now-at > least {
			out = append(out, fmt.Sprintf("CPU %d: in a %s exit at %#x for %.1f s", v.index, exitName(v.live.kind.Load()), v.live.addr.Load(),
				float64(now-at)/float64(whp.TicksPerSecond())))
		}
	}
	return out
}

// Load is what a device of the guest's has to do.
type Load struct {
	Device string
	// Waiting is how many of the guest's requests it has out that it is to
	// answer by itself, and Answered how many it has answered.
	Waiting  int
	Answered uint64
}

// Loads returns the loads of the guest's devices that count them.
func (p *Probe) Loads() []Load {
	p.mu.Lock()
	m := p.m
	p.mu.Unlock()
	if m == nil {
		return nil
	}
	var out []Load
	for i, t := range m.transports() {
		if d, ok := t.Device().(interface{ Load() (int, uint64) }); ok {
			waiting, answered := d.Load()
			out = append(out, Load{fmt.Sprintf("virtio %d (%T)", i, d), waiting, answered})
		}
	}
	return out
}

// Usage reports what the guest uses, or false if it is not running.
func (p *Probe) Usage() (Usage, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		return Usage{}, false
	}
	var u Usage
	for _, v := range p.m.cpus {
		if total, _, err := p.m.part.VPRuntime(v.index); err == nil {
			u.CPUTime += total
		}
	}
	u.Committed, u.Peak = p.m.mem.Committed()
	return u, true
}

// betweenCancels, set by tests, is called after each cancel cancelOnStop
// makes, to hold it up as a busy host does.
var betweenCancels func()

// cancelOnStop waits until the guest is to stop, because a vCPU stopped it
// or ctx was canceled, and then makes every vCPU's Run return until all
// their loops have, which stopped reports. It keeps canceling, because a
// vCPU between two Run calls may miss a cancel and sleep in the next one.
func (m *machine) cancelOnStop(ctx context.Context, stopped <-chan struct{}) {
	select {
	case <-ctx.Done():
		m.stop.stop("canceled", false, nil)
	case <-m.stop.Done():
	case <-stopped:
		return
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		for _, v := range m.cpus {
			m.part.Cancel(v.index)
			if betweenCancels != nil {
				betweenCancels()
			}
		}
		select {
		case <-stopped:
			return
		case <-tick.C:
		}
	}
}

// drain waits for devices working outside the vCPU threads to finish, then
// closes every transport so nothing more reaches guest memory. It reports
// whether the devices finished.
func (m *machine) drain(ctx context.Context) bool {
	m.devMu.Lock()
	m.draining = true
	m.devMu.Unlock()
	ts := m.transports()
	var busy []string
	for i, t := range ts {
		if d, ok := t.Device().(drainer); ok && !d.Drain(ctx) {
			busy = append(busy, fmt.Sprintf("virtio %d (%T)", i, d))
		}
	}
	if len(busy) > 0 {
		m.logf("devices still busy: %s", strings.Join(busy, ", "))
	}
	idle := len(busy) == 0
	for _, t := range ts {
		t.Close()
	}
	return idle
}

// transports are the transports of every function the bus has had.
func (m *machine) transports() []*virtio.Transport {
	m.devMu.Lock()
	defer m.devMu.Unlock()
	return slices.Clone(m.virtio)
}

// spin keeps the thread for d, which is too short to sleep.
func spin(d time.Duration) {
	for end := whp.Ticks() + int64(d.Seconds()*float64(whp.TicksPerSecond())); whp.Ticks() < end; {
	}
}

func (m *machine) configure() error {
	p := m.part
	count := uint32(m.cfg.CPUs)
	if err := p.SetProperty(whp.PropProcessorCount, unsafe.Pointer(&count), 4); err != nil {
		return err
	}
	apicMode := uint32(whp.ApicModeXApic)
	if err := p.SetProperty(whp.PropLocalApicEmulationMode, unsafe.Pointer(&apicMode), 4); err != nil {
		return err
	}
	if count > 1 {
		exits := uint64(whp.ExtendedInitSipi)
		if err := p.SetProperty(whp.PropExtendedVmExits, unsafe.Pointer(&exits), 8); err != nil {
			m.logf("start-up interrupts are left to the hypervisor: %v", err)
		} else {
			var hold func()
			if m.holdStart > 0 {
				hold = func() { spin(m.holdStart) }
			}
			m.starter = newStarter(int(count), func(kind, index, vector uint32) error {
				return p.RequestInterrupt(kind, 0, index, vector)
			}, p.VPIntercepts, hold)
		}
	}
	msrAction := uint32(whp.MsrIgnoreWriteReadZero)
	if err := p.SetProperty(whp.PropUnimplementedMsrAction, unsafe.Pointer(&msrAction), 4); err != nil {
		m.logf("unimplemented-MSR action not set: %v", err)
	}
	// Hyper-V enlightenments give the guest its TSC and APIC timer
	// frequencies. Without them Linux cannot calibrate its clock, since
	// there is no PIT, HPET or ACPI timer.
	// WHV_SYNTHETIC_PROCESSOR_FEATURES_BANKS {BanksCount, Reserved, Bank0}
	var supported, wanted [2]uint64
	if err := whp.Capability(whp.CapSyntheticFeaturesBanks, unsafe.Pointer(&supported), 16); err != nil {
		return err
	}
	wanted[0] = 1
	wanted[1] = supported[1] & (whp.SynHypervisorPresent | whp.SynHv1 | whp.SynVpRunTime | whp.SynPartitionRefCount |
		whp.SynIntrCtrlRegs | whp.SynHypercallRegs | whp.SynVpIndex | whp.SynPartitionRefTsc | whp.SynFrequencyRegs)
	if err := p.SetProperty(whp.PropSyntheticFeaturesBanks, unsafe.Pointer(&wanted), 16); err != nil {
		return err
	}
	return p.Setup()
}

// setBootRegisters sets the boot processor's state as the 64-bit boot
// protocol requires, or PVH, for a kernel that starts so.
func (m *machine) setBootRegisters(l boot.Layout) error {
	if l.StartInfo != 0 {
		data := whp.Segment(0, 0xffffffff, boot.SelData, boot.PVHAttrData)
		return m.part.SetRegs(0, []uint32{whp.RegRip, whp.RegRbx, whp.RegRflags,
			whp.RegCs, whp.RegDs, whp.RegEs, whp.RegSs, whp.RegFs, whp.RegGs,
			whp.RegCr4, whp.RegEfer, whp.RegCr0},
			[]whp.RegValue{whp.Reg64(l.Entry), whp.Reg64(l.StartInfo), whp.Reg64(2),
				whp.Segment(0, 0xffffffff, boot.SelCode, boot.PVHAttrCode), data, data, data, data, data,
				whp.Reg64(0), whp.Reg64(0), whp.Reg64(boot.PVHCR0)})
	}
	data := whp.Segment(0, 0xffffffff, boot.SelData, boot.AttrData)
	names := []uint32{whp.RegRip, whp.RegRsi, whp.RegRflags, whp.RegCs, whp.RegDs, whp.RegEs, whp.RegSs, whp.RegFs, whp.RegGs,
		whp.RegGdtr, whp.RegCr3, whp.RegCr4, whp.RegEfer, whp.RegCr0}
	values := []whp.RegValue{
		whp.Reg64(l.Entry), whp.Reg64(boot.ZeroPage), whp.Reg64(2),
		whp.Segment(0, 0xffffffff, boot.SelCode, boot.AttrCode64), data, data, data, data, data,
		whp.Table(boot.GDTAddr, 0x1f),
		whp.Reg64(boot.PML4Addr),
		whp.Reg64(boot.CR4),
		whp.Reg64(boot.EFER),
		whp.Reg64(boot.CR0),
	}
	names = append(names, whp.RegMtrrDefType)
	values = append(values, whp.Reg64(mtrrDefTypeWB))
	return m.part.SetRegs(0, names, values)
}

// mtrrDefTypeWB is IA32_MTRR_DEF_TYPE with MTRRs on (bit 11), fixed ranges
// off and write-back (6) as the default type, which every vCPU starts
// with. With MTRRs off, as WHP leaves them, Linux maps memory that is not
// RAM uncached, even when it asks for write-back, as for a region from
// MapRegion: reads of it ran at some 60 MB/s. The hypervisor's own page
// tables, not the guest's MTRRs, give RAM its type.
const mtrrDefTypeWB = 1<<11 | 6

// prepareCPUs describes the vCPUs' topology in CPUID, holds every
// application processor until the boot processor starts it with INIT and
// SIPI, and returns each vCPU's local APIC id for the MADT. WHP takes CPUID
// results for a VP only once it exists, so this runs after CreateVP. tscHz
// and apicHz are the clocks' frequencies, 0 if they are not known.
func (m *machine) prepareCPUs(tscHz, apicHz uint64) ([]uint32, error) {
	described := cpuidTopology(len(m.cpus))
	if m.cfg.Kernel.IsPVH() {
		described = append(described, cpuidClocks(tscHz, apicHz)...)
	}
	var results []whp.CpuidResult2
	for _, r := range described {
		results = append(results, whp.CpuidResult2(r))
	}
	if err := m.part.SetCpuidResults(results); err != nil {
		return nil, fmt.Errorf("describing the processors: %w", err)
	}
	var ids []uint32
	for _, v := range m.cpus {
		if v.index != 0 {
			err := m.part.SetRegs(v.index, []uint32{whp.RegInternalActivityState, whp.RegMtrrDefType},
				[]whp.RegValue{whp.Reg64(whp.ActivityStartupSuspend), whp.Reg64(mtrrDefTypeWB)})
			if err != nil {
				return nil, fmt.Errorf("holding CPU %d until the guest starts it: %w", v.index, err)
			}
		}
		values := make([]whp.RegValue, 1)
		if err := m.part.GetRegs(v.index, []uint32{whp.RegApicId}, values); err != nil {
			return nil, fmt.Errorf("reading CPU %d's APIC id: %w", v.index, err)
		}
		if values[0][0] != uint64(v.index) {
			// cpuidTopology numbers the cores by VP index.
			return nil, fmt.Errorf("CPU %d has APIC id %d; runwhp expects APIC ids to follow processor numbers", v.index, values[0][0])
		}
		ids = append(ids, uint32(values[0][0]))
	}
	return ids, nil
}

// loop runs the vCPU until the guest is to stop.
func (v *vcpu) loop() {
	m := v.m
	var exit whp.ExitContext
	for !m.stop.isStopped() {
		if err := m.part.Run(v.index, &exit); err != nil {
			m.stop.stop("", false, fmt.Errorf("%w%s", err, v.on()))
			return
		}
		began := whp.Ticks()
		reason := exit.Reason()
		if reason == whp.ExitMemoryAccess && m.mem.Contains(exit.MemGpa(), 1) {
			// RAM is never a device's: the guest touched a chunk that is
			// not mapped yet.
			reason = exitMemFault
		} else if reason == whp.ExitMemoryAccess && m.regionAt(exit.MemGpa()) != nil {
			// Nor is read-only memory: a chunk of it not mapped yet, or a
			// write.
			reason = exitRegionFault
		} else if reason == whp.ExitMemoryAccess && m.shared.Load().contains(exit.MemGpa()) {
			reason = exitSharedFault
		}
		v.live.kind.Store(reason)
		switch reason {
		case whp.ExitMemoryAccess, exitMemFault, exitRegionFault, exitSharedFault:
			v.live.addr.Store(exit.MemGpa())
		case whp.ExitIoPort:
			v.live.addr.Store(uint64(exit.IoPort()))
		default:
			v.live.addr.Store(0)
		}
		v.live.exitAt.Store(began)
		kind := v.handle(reason, &exit)
		took := whp.Ticks() - began
		v.live.exitAt.Store(0)
		v.live.exits.Add(1)
		v.exits[kind]++
		v.exitTicks[kind] += took
		if took > v.longest.ticks {
			v.longest.ticks, v.longest.kind = took, kind
			v.longest.gpa = 0
			if kind != whp.ExitIoPort && kind != whp.ExitHalt && kind != whp.ExitCanceled {
				v.longest.gpa = exit.MemGpa()
			} else if kind == whp.ExitIoPort {
				v.longest.gpa = uint64(exit.IoPort())
			}
		}
	}
}

// handle serves one exit, and returns the kind to count it as: its reason,
// or exitMmioFast.
func (v *vcpu) handle(reason uint32, exit *whp.ExitContext) uint32 {
	m := v.m
	switch reason {
	case exitMemFault:
		if err := v.fault(exit); err != nil {
			v.dump()
			m.stop.stop("", false, err)
		}
	case exitRegionFault:
		if err := v.regionFault(exit); err != nil {
			v.dump()
			m.stop.stop("", false, err)
		}
	case exitSharedFault:
		if err := m.shared.Load().fault(exit.MemGpa()); err != nil {
			m.stop.stop("", false, fmt.Errorf("%w%s", err, v.on()))
		}
	case whp.ExitIoPort:
		if err := v.handleIO(exit); err != nil {
			m.stop.stop("", false, err)
		}
	case whp.ExitHalt:
		if exit.Rflags()&0x200 == 0 {
			m.logf("CPU %d halted with interrupts disabled at rip %#x", v.index, exit.Rip())
			m.stop.park(int(v.index))
		}
	case whp.ExitCanceled:
	case whp.ExitUnrecoverableException:
		v.dump()
		m.stop.stop("triple fault"+v.on(), false, nil)
	case whp.ExitMemoryAccess:
		if v.fastMmio(exit) {
			return exitMmioFast
		}
		v.mmioOps[opcode(exit.InstructionBytes())]++
		if err := v.emu.TryMmio(exit); err != nil {
			v.dump()
			m.stop.stop("", false, fmt.Errorf("%w%s", err, v.on()))
		}
	case whp.ExitApicInitSipi:
		if err := m.starter.interrupt(v.index, icr(exit.ApicIcr()), m.stop.Done()); err != nil {
			m.stop.stop("", false, fmt.Errorf("starting a processor: %w%s", err, v.on()))
		}
	case whp.ExitApicEoi:
		// Only level-triggered interrupts report EOI; none are used.
	default:
		v.dump()
		m.stop.stop("", false, fmt.Errorf("unhandled exit reason %#x at rip %#x%s", reason, exit.Rip(), v.on()))
	}
	return reason
}

// Kinds of exit counted apart from their reasons: memory-access exits on
// RAM that was not mapped yet, those served without the emulator, and
// those on read-only memory.
const (
	exitMemFault    = 0x10001
	exitMmioFast    = 0x10002
	exitRegionFault = 0x10003
	exitSharedFault = 0x10004
)

// fault maps the RAM a memory-access exit touched, so the instruction can
// run again. The same vCPU faulting again and again at one address means
// mapping does not take, and stops the guest rather than spin.
func (v *vcpu) fault(exit *whp.ExitContext) error {
	gpa, rip := exit.MemGpa(), exit.Rip()
	if v.repeated(gpa, rip) {
		return fmt.Errorf("the guest keeps faulting on RAM at %#x, rip %#x%s", gpa, rip, v.on())
	}
	if boottrace.On {
		defer boottrace.Span(fmt.Sprintf("vm fault %#x on CPU %d, rip %#x", gpa&^(2<<20-1), v.index, rip))()
	}
	_, err := v.m.mem.Fault(gpa)
	return err
}

// repeated reports whether the vCPU has faulted at gpa from rip many
// times in a row.
func (v *vcpu) repeated(gpa, rip uint64) bool {
	if gpa == v.lastFault[0] && rip == v.lastFault[1] {
		v.faultRepeats++
		return v.faultRepeats > 8
	}
	v.lastFault, v.faultRepeats = [2]uint64{gpa, rip}, 0
	return false
}

// regionFault maps the chunk of read-only memory a memory-access exit
// touched, as fault does RAM. A write to it stops the guest.
func (v *vcpu) regionFault(exit *whp.ExitContext) error {
	gpa, rip := exit.MemGpa(), exit.Rip()
	if v.repeated(gpa, rip) {
		return fmt.Errorf("the guest keeps faulting on read-only memory at %#x, rip %#x%s", gpa, rip, v.on())
	}
	if boottrace.On {
		defer boottrace.Span(fmt.Sprintf("vm read-only memory fault %#x on CPU %d, rip %#x", gpa&^(regionChunk-1), v.index, rip))()
	}
	kind, _ := exit.MemAccess()
	if err := v.m.regionAt(gpa).fault(gpa, kind == whp.AccessWrite); err != nil {
		return fmt.Errorf("%w%s", err, v.on())
	}
	return nil
}

func (v *vcpu) handleIO(exit *whp.ExitContext) error {
	m := v.m
	info := exit.IoInfo()
	port := exit.IoPort()
	size := (info >> 1) & 7
	if info&0x10 != 0 {
		v.dump()
		return fmt.Errorf("string I/O on port %#x is not implemented (rip %#x%s)", port, exit.Rip(), v.on())
	}
	v.ioPorts[port]++
	rax := exit.IoRax()
	if port == DoorbellPort && info&1 != 0 && size == 4 && m.cfg.Doorbell != nil {
		m.cfg.Doorbell(m, uint32(rax))
		return m.part.SetRegs(v.index, []uint32{whp.RegRip}, []whp.RegValue{whp.Reg64(exit.Rip() + exit.InstrLen())})
	}
	m.portMu.Lock()
	if info&1 != 0 { // OUT
		m.portOut(port, uint32(rax))
	} else { // IN
		val := uint64(m.portIn(port))
		switch size {
		case 1:
			rax = rax&^0xff | val&0xff
		case 2:
			rax = rax&^0xffff | val&0xffff
		default:
			rax = val & 0xffffffff
		}
	}
	m.portMu.Unlock()
	return m.part.SetRegs(v.index, []uint32{whp.RegRip, whp.RegRax}, []whp.RegValue{whp.Reg64(exit.Rip() + exit.InstrLen()), whp.Reg64(rax)})
}

// portIn and portOut serve port I/O with portMu held.
func (m *machine) portIn(port uint16) uint32 {
	switch {
	case port >= uartBase && port < uartBase+8:
		return uint32(m.uart.read(port - uartBase))
	case port == 0x71:
		return uint32(m.rtcRead())
	case port == boot.SleepStatusPort:
		return boot.SleepWakeStatus
	case port == boot.ResetPort && m.cfg.Kernel.IsPVH():
		// The i8042's status too: FreeBSD, which asks no table whether
		// there is one, takes 0xff for one that is busy, and reads it
		// 65,535 times, 0.3 s, before it gives up.
		return 0
	}
	return 0xffffffff // nothing there: PIC, PIT, PCI and i8042 all read as absent
}

func (m *machine) portOut(port uint16, val uint32) {
	switch {
	case port >= uartBase && port < uartBase+8:
		m.uart.write(port-uartBase, byte(val))
	case port == 0x70:
		m.rtcIndex = byte(val) & 0x7f
	case port == boot.ResetPort && byte(val) == boot.ResetValue:
		// The FADT reset register, which is also the i8042 reset pulse.
		boottrace.Mark("vm reset written")
		m.stop.stop("guest requested reset", true, nil)
	case port == boot.SleepControlPort:
		// The FADT sleep control register: soft-off is the only state the
		// DSDT names, so whatever state is entered stops the guest.
		if typ, enter := boot.SleepRequest(byte(val)); enter {
			m.stop.stop(fmt.Sprintf("guest powered off (sleep type %d)", typ), false, nil)
		}
	}
}

// rtcRead answers CMOS clock reads. Linux 6.6 reads the RTC even when the
// FADT says there is none, and spends over a second retrying if it is absent.
func (m *machine) rtcRead() byte {
	bcd := func(n int) byte { return byte(n/10<<4 | n%10) }
	now := time.Now().UTC()
	switch m.rtcIndex {
	case 0x00:
		return bcd(now.Second())
	case 0x02:
		return bcd(now.Minute())
	case 0x04:
		return bcd(now.Hour())
	case 0x06:
		return bcd(int(now.Weekday()) + 1)
	case 0x07:
		return bcd(now.Day())
	case 0x08:
		return bcd(int(now.Month()))
	case 0x09:
		return bcd(now.Year() % 100)
	case 0x32:
		return bcd(now.Year() / 100)
	case 0x0a:
		return 0x26 // no update in progress
	case 0x0b:
		return 0x02 // 24-hour, BCD
	case 0x0d:
		return 0x80 // battery good
	}
	return 0
}

// Slice implements virtio.Memory over guest RAM.
func (m *machine) Slice(addr, n uint64) ([]byte, bool) { return m.mem.Slice(addr, n) }

// Contains and Discard implement virtio.Discarder over guest RAM.
func (m *machine) Contains(addr, n uint64) bool { return m.mem.Contains(addr, n) }
func (m *machine) Discard(addr, n uint64) bool  { return m.mem.Discard(addr, n) }

// fastMmio serves a memory-mapped access without the instruction emulator
// when its instruction is a plain mov between a register and a device's
// registers, as Linux's readl and writel are, in 64-bit mode with nothing
// pending. That takes one or two register calls; the emulator also reads
// some 30 registers, writes 18, and translates the instruction's virtual
// address, which took 10-20 us an access. It reports false, having done
// nothing, for anything else, which the emulator serves as before.
func (v *vcpu) fastMmio(exit *whp.ExitContext) bool {
	const rflagsTF = 1 << 8
	state := exit.ExecutionState()
	if state&whp.StateEferLma == 0 || exit.CsAttributes()&whp.SegmentLong == 0 ||
		state&(whp.StateInterruptionPending|whp.StateInterruptShadow) != 0 || exit.Rflags()&rflagsTF != 0 {
		return false
	}
	op, ok := decodeMov(v.instruction(exit))
	if !ok {
		return false
	}
	kind, _ := exit.MemAccess()
	gpa := exit.MemGpa()
	if kind != whp.AccessRead && kind != whp.AccessWrite || op.write != (kind == whp.AccessWrite) || !v.m.device(gpa, op.size) {
		return false
	}
	m := v.m
	reg := uint32(whp.RegRax + op.reg)
	data := v.mmioData[:op.size]
	var old uint64
	if op.write || op.merge {
		v.regNames[0] = reg
		if err := m.part.GetRegs(v.index, v.regNames[:1], v.regValues[:1]); err != nil {
			return false
		}
		old = v.regValues[0][0]
	}
	if op.write {
		for i := range data {
			data[i] = byte(old >> (8 * i))
		}
	}
	v.mmio(gpa, data, op.write)

	n := 0
	if !op.write {
		var val uint64
		for i, b := range data {
			val |= uint64(b) << (8 * i)
		}
		if op.merge {
			mask := uint64(1)<<(8*op.size) - 1
			val = old&^mask | val
		}
		// A 32-bit result clears the register's upper half, as the
		// processor would; val already has it clear.
		v.regNames[0], v.regValues[0] = reg, whp.Reg64(val)
		n = 1
	}
	v.regNames[n], v.regValues[n] = whp.RegRip, whp.Reg64(exit.Rip()+uint64(op.length))
	if err := m.part.SetRegs(v.index, v.regNames[:n+1], v.regValues[:n+1]); err != nil {
		v.dump()
		m.stop.stop("", false, fmt.Errorf("completing a device access at rip %#x: %w%s", exit.Rip(), err, v.on()))
	}
	return true
}

// instruction returns the instruction that made a memory access, up to the
// end of its page. The hypervisor fetches none for a write to a page mapped
// read-only, which PCI's configuration space is, so for those it comes from
// the guest's memory. Where a page of the kernel's code lies is remembered,
// since the kernel makes these writes from the same few places.
func (v *vcpu) instruction(exit *whp.ExitContext) []byte {
	code := exit.InstructionBytes()
	if len(code) > 0 || !inECAM(exit.MemGpa(), 1) {
		return code
	}
	rip := exit.Rip()
	page, ok := v.codePages[rip>>12]
	if !ok {
		gpa, ok := v.m.part.TranslateGva(v.index, rip)
		if !ok {
			return nil
		}
		page = gpa &^ 0xfff
		if rip>>63 != 0 {
			if v.codePages == nil {
				v.codePages = map[uint64]uint64{}
			}
			v.codePages[rip>>12] = page
		}
	}
	code, _ = v.m.mem.Slice(page+rip&0xfff, min(16, 0x1000-rip&0xfff))
	return code
}

// device reports whether [gpa, gpa+n) lies within one device's registers:
// the I/O APIC's, a single PCI function's, or PCI's configuration space.
func (m *machine) device(gpa uint64, n int) bool {
	last := gpa + uint64(n) - 1
	switch {
	case gpa >= boot.IOAPICBase && last < boot.IOAPICBase+0x1000:
		return true
	case inECAM(gpa, n):
		return true
	}
	f, _ := m.pci.window(gpa)
	g, _ := m.pci.window(last)
	return f != nil && f == g
}

// mmio serves one memory-mapped access, decoded by fastMmio or the
// instruction emulator. The I/O APIC and each function take their own locks.
func (v *vcpu) mmio(gpa uint64, data []byte, write bool) {
	m := v.m
	v.mmioCount++
	var val uint64
	if write {
		for i, b := range data {
			val |= uint64(b) << (8 * i)
		}
	}
	f, off := m.pci.window(gpa)
	switch {
	case gpa >= boot.IOAPICBase && gpa < boot.IOAPICBase+0x1000:
		if write {
			m.ioapic.write(gpa-boot.IOAPICBase, uint32(val))
		} else {
			val = uint64(m.ioapic.read(gpa - boot.IOAPICBase))
		}
	case f != nil:
		if write {
			f.Write(off, len(data), val)
		} else {
			val = f.Read(off, len(data))
		}
	case inECAM(gpa, len(data)):
		if write {
			m.pci.configWrite(gpa-pciECAM, len(data), val)
		} else {
			val = m.pci.configRead(gpa-pciECAM, len(data))
		}
	case m.mem.Contains(gpa, uint64(len(data))):
		// RAM the emulator reaches through us, such as the memory operand
		// of an instruction that also touches a device.
		b, _ := m.mem.Slice(gpa, uint64(len(data)))
		if write {
			copy(b, data)
		} else {
			copy(data, b)
		}
		return
	default:
		if page := gpa &^ 0xfff; !v.unknownPages[page] {
			v.unknownPages[page] = true
			m.logf("access to unbacked MMIO page %#x ignored%s", page, v.on())
		}
		val = ^uint64(0)
	}
	if !write {
		for i := range data {
			data[i] = byte(val >> (8 * i))
		}
	}
}

func (v *vcpu) dump() {
	names := []uint32{whp.RegRip, whp.RegRsp, whp.RegRflags, whp.RegCr0, whp.RegCr2, whp.RegCr3, whp.RegCr4, whp.RegEfer}
	values := make([]whp.RegValue, len(names))
	if err := v.m.part.GetRegs(v.index, names, values); err != nil {
		v.m.logf("register dump failed%s: %v", v.on(), err)
		return
	}
	v.m.logf("rip=%#x rsp=%#x rflags=%#x cr0=%#x cr2=%#x cr3=%#x cr4=%#x efer=%#x%s",
		values[0][0], values[1][0], values[2][0], values[3][0], values[4][0], values[5][0], values[6][0], values[7][0], v.on())
}

// exitName names a kind of exit in the stats.
func exitName(kind uint32) string {
	switch kind {
	case whp.ExitIoPort:
		return "io"
	case whp.ExitHalt:
		return "halt"
	case whp.ExitCanceled:
		return "canceled"
	case whp.ExitMemoryAccess:
		return "mmio"
	case exitMmioFast:
		return "mmio-fast"
	case exitMemFault:
		return "memfault"
	case exitRegionFault:
		return "regionfault"
	case exitSharedFault:
		return "sharedfault"
	case whp.ExitUnrecoverableException:
		return "triple-fault"
	case whp.ExitApicInitSipi:
		return "start-up interrupt"
	case whp.ExitApicEoi:
		return "eoi"
	}
	return fmt.Sprintf("%#x", kind)
}

func (m *machine) stats() []string {
	exits, ioPorts, mmioCount := map[uint32]int{}, map[uint16]int{}, 0
	ticks, ops := map[uint32]int64{}, map[uint16]int{}
	var perCPU []string
	slowest := m.cpus[0]
	for _, v := range m.cpus {
		if v.longest.ticks > slowest.longest.ticks {
			slowest = v
		}
		total := 0
		for reason, n := range v.exits {
			exits[reason] += n
			ticks[reason] += v.exitTicks[reason]
			total += n
		}
		for port, n := range v.ioPorts {
			ioPorts[port] += n
		}
		for op, n := range v.mmioOps {
			ops[op] += n
		}
		mmioCount += v.mmioCount
		perCPU = append(perCPU, fmt.Sprintf("%d=%d", v.index, total))
	}
	name := exitName
	var parts, handling []string
	perSecond := float64(whp.TicksPerSecond())
	for reason, n := range exits {
		parts = append(parts, fmt.Sprintf("%s=%d", name(reason), n))
		if reason != whp.ExitCanceled {
			handling = append(handling, fmt.Sprintf("%s=%.1fus", name(reason), float64(ticks[reason])/perSecond/float64(n)*1e6))
		}
	}
	sort.Strings(parts)
	sort.Strings(handling)
	out := []string{"exits: " + strings.Join(parts, " "), "exit handling (average): " + strings.Join(handling, " ")}
	if l := slowest.longest; l.ticks > 0 {
		out = append(out, fmt.Sprintf("longest exit: %s at %#x on CPU %d, %.1f ms", name(l.kind), l.gpa, slowest.index, float64(l.ticks)/perSecond*1e3))
	}
	if len(m.cpus) > 1 {
		out = append(out, "exits per CPU: "+strings.Join(perCPU, " "))
	}
	if len(ops) > 0 {
		out = append(out, "mmio instructions emulated: "+topOpcodes(ops, 5))
	}

	type portCount struct {
		port uint16
		n    int
	}
	var ports []portCount
	for p, n := range ioPorts {
		ports = append(ports, portCount{p, n})
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].n > ports[j].n })
	parts = parts[:0]
	for i, p := range ports {
		if i == 8 {
			break
		}
		parts = append(parts, fmt.Sprintf("%#x=%d", p.port, p.n))
	}
	out = append(out, "busiest ports: "+strings.Join(parts, " "))
	if m.uart != nil {
		out = append(out, fmt.Sprintf("console: %d lines, %d bytes", m.uart.lines, m.uart.bytes))
	}
	if m.ioapic != nil {
		out = append(out, fmt.Sprintf("mmio accesses: %d, interrupts delivered through the I/O APIC: %d, by MSI: %d", mmioCount, m.ioapic.deliveredCount(), m.pci.interrupts()))
	}
	if m.mem != nil {
		out = append(out, m.mem.stats())
		for _, r := range m.regions {
			out = append(out, r.stats())
		}
	}
	for i, t := range m.transports() {
		switch d := t.Device().(type) {
		case *virtio.Blk:
			out = append(out, fmt.Sprintf("virtio %d: blk %q, %d requests, %d MiB read, %d MiB written, %d flushes, %d discards, at most %d at once",
				i, d.Serial, d.Requests.Load(), d.BytesRead.Load()>>20, d.BytesWritten.Load()>>20, d.Flushes.Load(), d.Discards.Load(), d.MaxInflight.Load()))
		case *virtio.Console:
			out = append(out, fmt.Sprintf("virtio %d: console, %d bytes from the guest, %d to it", i, d.BytesWritten.Load(), d.BytesRead.Load()))
		case *virtio.Net:
			out = append(out, fmt.Sprintf("virtio %d: net, %d frames (%d KiB) from the guest, %d frames (%d KiB) to it, %d dropped",
				i, d.TxFrames.Load(), d.TxBytes.Load()>>10, d.RxFrames.Load(), d.RxBytes.Load()>>10, d.RxDropped.Load()))
		case *virtio.Balloon:
			out = append(out, fmt.Sprintf("virtio %d: %s", i, d.Stats()))
		case *virtio.Pmem:
			out = append(out, fmt.Sprintf("virtio %d: %s", i, d.Stats()))
		case *virtio.Fs:
			out = append(out, fmt.Sprintf("virtio %d: fs %q, %d requests (%d on the vCPU that sent them), %d KiB from the guest, %d KiB to it",
				i, d.Tag, d.Requests.Load(), d.Inline.Load(), d.BytesIn.Load()>>10, d.BytesOut.Load()>>10))
		}
	}
	return out
}
