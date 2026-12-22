//go:build windows

package vmm

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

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

// memInfoView says whether a container in a guest that grows sees its own
// memory in /proc/meminfo rather than what the guest has now.
// RUNWHP_MEMINFO=0 turns the view off.
func memInfoView() bool { return os.Getenv("RUNWHP_MEMINFO") != "0" }

// plugLayout is how a guest of shape boots. Containers' guests that are
// big enough grow on runwhp's own kernel, which has virtio-mem; other
// kernels, volume servers and helpers boot with all their memory.
// RUNWHP_VIRTIO_MEM=0 has every guest boot with all of it, and 1 lets a
// guest on another kernel grow, which needs that kernel to have
// virtio-mem and memory hot-plug.
func plugLayout(shape GuestShape) hotplug {
	env := os.Getenv("RUNWHP_VIRTIO_MEM")
	if !shape.Grow || env == "0" || !shape.ownKernel() && env != "1" {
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
	// plugged is signalled as the guest's driver changes what is plugged.
	plugged chan struct{}
	logf    func(string, ...any)

	mu     sync.Mutex
	policy memplug.Policy
	// limit is the container's memory, and extra its members': the guest
	// is plugged up to the two together.
	limit, extra uint64
	// asked is when the request the guest is plugging towards was made,
	// and from what it had plugged then; zero once it has it all.
	asked     time.Time
	askedFrom uint64
	// history is what the host last did and saw, kept for onOOM; lastHigh
	// the crossings of the last report.
	history  []string
	lastHigh uint64

	// onOOM, if set before run, is told of an OOM kill in the guest, with
	// the history, for a log that is kept without --debug.
	onOOM func(line string, history []string)
	// onShrink, if set before run, tells init the guest is to give memory
	// back; it must not block.
	onShrink func()
}

// request asks the guest to have want bytes plugged, and returns what it
// is asked for; m.mu is held.
func (m *memPlug) request(want, plugged uint64) uint64 {
	got := m.dev.SetRequested(want)
	if got > plugged {
		m.asked, m.askedFrom = time.Now(), plugged
	} else if got < plugged && m.onShrink != nil {
		m.onShrink()
	}
	return got
}

// historyLen is how many of memPlug's notes onOOM is told.
const historyLen = 16

// note logs what the host did or saw, and keeps it in the history. m.mu is
// held.
func (m *memPlug) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	m.logf("%s", line)
	if len(m.history) == historyLen {
		m.history = m.history[1:]
	}
	m.history = append(m.history, time.Now().Format("15:04:05.000")+" "+line)
}

func newMemPlug(p hotplug, limit uint64, logf func(string, ...any)) *memPlug {
	m := &memPlug{
		dev:     virtio.NewMem(p.addr, p.size, vm.ChunkSize),
		base:    p.base,
		reports: make(chan *guestspec.MemoryReport, 1),
		plugged: make(chan struct{}, 1),
		logf:    logf,
		policy:  memplug.Policy{Base: p.base, Cap: memplug.CapFor(limit)},
		limit:   limit,
	}
	// Called on the vCPU that served the driver, with the device's lock
	// held: it only signals.
	m.dev.OnChange = func(uint64) {
		select {
		case m.plugged <- struct{}{}:
		default:
		}
	}
	return m
}

// deliver is eventWriter's onMemory. A report not yet looked at gives way
// to a newer one: the counts in it only grow. An OOM kill the older one
// reported is carried on, as init reports a kill only once.
func (m *memPlug) deliver(r *guestspec.MemoryReport) {
	for {
		select {
		case m.reports <- r:
			return
		default:
		}
		select {
		case old := <-m.reports:
			if old.OOM != "" && r.OOM == "" {
				c := *r
				c.OOM = old.OOM
				r = &c
			}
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
		case <-m.plugged:
			m.mu.Lock()
			plugged, requested := m.dev.Plugged.Load(), m.dev.Requested.Load()
			if !m.asked.IsZero() && plugged >= requested && plugged > m.askedFrom {
				m.note("memory: %d MiB plugged past %d MiB, %d MiB of it in %d ms",
					plugged>>20, m.base>>20, (plugged-m.askedFrom)>>20, time.Since(m.asked).Milliseconds())
				m.asked = time.Time{}
			}
			if want, ok := m.policy.Plugged(plugged, requested); ok {
				got := m.request(want, plugged)
				m.note("memory: memory.high crossed while %d MiB were plugged: %d MiB requested past %d MiB",
					plugged>>20, got>>20, m.base>>20)
			}
			m.mu.Unlock()
		case r := <-m.reports:
			m.mu.Lock()
			plugged, requested := m.dev.Plugged.Load(), m.dev.Requested.Load()
			if r.OOM != "" {
				line := fmt.Sprintf("memory: an OOM kill in the guest, %d MiB plugged of %d requested: %s",
					plugged>>20, requested>>20, r.OOM)
				m.logf("%s", line)
				if m.onOOM != nil {
					go m.onOOM(line, slices.Clone(m.history))
				}
			}
			if want, ok := m.policy.Next(memplug.Report{MemTotal: r.MemTotal, MemAvailable: r.MemAvailable, High: r.High, Thrash: r.Thrash, At: r.At}, plugged, requested); ok {
				got := m.request(want, plugged)
				m.note("memory: %d MiB, %d available, memory.high crossed %d times: %d MiB requested past %d MiB",
					r.MemTotal>>20, r.MemAvailable>>20, r.High, got>>20, m.base>>20)
			} else if r.High > m.lastHigh {
				m.note("memory: %d MiB, %d available, memory.high crossed %d times, %d MiB plugged of %d requested: no more asked",
					r.MemTotal>>20, r.MemAvailable>>20, r.High, plugged>>20, requested>>20)
			}
			m.lastHigh = r.High
			m.mu.Unlock()
		}
	}
}

// setLimit changes the container's memory, as init already holds it to:
// what is plugged past the new limit is unplugged at once.
func (m *memPlug) setLimit(limit uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.limit = limit
	m.setCap()
}

// setExtra sets the memory of the guest's members, all together, which
// the guest is plugged for besides the container's: what is plugged past
// the new sum is unplugged at once.
func (m *memPlug) setExtra(extra uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.extra = extra
	m.setCap()
}

// setCap caps the guest at the container's memory and its members'; m.mu
// is held.
func (m *memPlug) setCap() {
	m.policy.Cap = memplug.CapFor(m.limit + m.extra)
	if m.dev.Requested.Load() > m.policy.Cap {
		m.request(m.policy.Cap, m.dev.Plugged.Load())
	}
}

// maxLimit is the most the container's memory can be raised to while it
// runs, besides its members'.
func (m *memPlug) maxLimit() uint64 {
	m.mu.Lock()
	extra := m.extra
	m.mu.Unlock()
	if total := m.base + m.dev.RegionSize(); total > extra {
		return total - extra
	}
	return 0
}

// room is how much memory a member may have besides the container's and
// the other members'.
func (m *memPlug) room() uint64 {
	m.mu.Lock()
	used := m.limit + m.extra
	m.mu.Unlock()
	if total := m.base + m.dev.RegionSize(); total > used {
		return total - used
	}
	return 0
}

// memory is the RAM the guest has now: what it booted with and what is
// plugged.
// hostLimit is the limit of the container whose guest it is.
func (m *memPlug) hostLimit() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.limit
}

func (m *memPlug) memory() uint64 { return m.base + m.dev.Plugged.Load() }
