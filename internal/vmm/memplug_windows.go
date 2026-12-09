//go:build windows

package vmm

import (
	"os"
	"sync"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/memplug"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
)

// hotplug is how a guest that grows boots: on base bytes of RAM, with a
// region of size bytes at addr for a virtio-mem device to plug the rest
// into. Its zero value is a guest that boots with all its memory.
type hotplug struct{ base, addr, size uint64 }

// hotplugCmdline has plugged memory come online as it is plugged, and in
// ZONE_MOVABLE as far as the kernel allows, so that it can be unplugged
// again.
const hotplugCmdline = " memhp_default_state=online memory_hotplug.online_policy=auto-movable"

// plugLayout is how a guest of shape boots. Containers' guests that are
// big enough grow on runwhp's own kernel, which has virtio-mem; other
// kernels, volume servers and helpers boot with all their memory.
// RUNWHP_VIRTIO_MEM=0 has every guest boot with all of it, and 1 lets a
// guest on another kernel grow, which needs that kernel to have
// virtio-mem and memory hot-plug.
func plugLayout(shape GuestShape) hotplug {
	env := os.Getenv("RUNWHP_VIRTIO_MEM")
	if !shape.Grow || env == "0" || shape.Kernel != "" && env != "1" {
		return hotplug{}
	}
	l := memplug.LayoutFor(shape.Memory)
	if l.Cap == 0 {
		return hotplug{}
	}
	// Room for all the machine's memory, so that the container's memory
	// can be raised while it runs; only what is plugged is ever backed.
	room := max(vm.MaxMemory(), shape.Memory) - l.Base
	size := (room + vm.HotplugAlign - 1) &^ (vm.HotplugAlign - 1)
	return hotplug{base: l.Base, addr: vm.HotplugBase(l.Base), size: size}
}

// memPlug plugs memory into a running guest that grows, and unplugs it, as
// init's reports say it needs.
type memPlug struct {
	dev     *virtio.Mem
	base    uint64
	reports chan *guestspec.MemoryReport
	logf    func(string, ...any)

	mu     sync.Mutex
	policy memplug.Policy
}

func newMemPlug(p hotplug, limit uint64, logf func(string, ...any)) *memPlug {
	return &memPlug{
		dev:     virtio.NewMem(p.addr, p.size, vm.ChunkSize),
		base:    p.base,
		reports: make(chan *guestspec.MemoryReport, 1),
		logf:    logf,
		policy:  memplug.Policy{Base: p.base, Cap: memplug.CapFor(limit)},
	}
}

// deliver is eventWriter's onMemory. A report not yet looked at gives way
// to a newer one: the counts in it only grow.
func (m *memPlug) deliver(r *guestspec.MemoryReport) {
	for {
		select {
		case m.reports <- r:
			return
		default:
		}
		select {
		case <-m.reports:
		default:
		}
	}
}

// run acts on init's reports until stop is closed.
func (m *memPlug) run(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case r := <-m.reports:
			m.mu.Lock()
			plugged, requested := m.dev.Plugged.Load(), m.dev.Requested.Load()
			if want, ok := m.policy.Next(memplug.Report{MemTotal: r.MemTotal, MemAvailable: r.MemAvailable, High: r.High}, plugged, requested); ok {
				got := m.dev.SetRequested(want)
				m.logf("memory: %d MiB, %d available, memory.high crossed %d times: %d MiB requested past %d MiB",
					r.MemTotal>>20, r.MemAvailable>>20, r.High, got>>20, m.base>>20)
			}
			m.mu.Unlock()
		}
	}
}

// setLimit changes the container's memory, as init already holds it to:
// what is plugged past the new limit is unplugged at once.
func (m *memPlug) setLimit(limit uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.policy.Cap = memplug.CapFor(limit)
	if m.dev.Requested.Load() > m.policy.Cap {
		m.dev.SetRequested(m.policy.Cap)
	}
}

// maxLimit is the most the container's memory can be raised to while it
// runs.
func (m *memPlug) maxLimit() uint64 { return m.base + m.dev.RegionSize() }

// memory is the RAM the guest has now: what it booted with and what is
// plugged.
func (m *memPlug) memory() uint64 { return m.base + m.dev.Plugged.Load() }
