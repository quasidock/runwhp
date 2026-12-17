// Package memplug decides how much memory the host plugs into a guest that
// boots on a small base and grows, through a virtio-mem device, up to its
// container's memory.
//
// A guest's page descriptors, a sixty-fourth of the RAM it boots with, are
// the host's for the guest's whole life, and so is memory the guest once
// used but frees only in pieces. A guest that boots on Base holds neither
// for memory it never needs. Init holds the container's memory.high a
// little under what the guest has, and reports each time the container
// crosses it: the host then plugs more at once, so the container is
// throttled for a moment rather than killed. Once the guest has been
// mostly idle a while, the host unplugs what it does not use.
package memplug

const (
	// Base is the RAM a guest that grows boots with.
	Base = 256 << 20
	// MinGrowth is the least room to grow a guest boots on Base for: one
	// whose memory is less than Base+MinGrowth boots with all of it.
	MinGrowth = 256 << 20
	// SubBlock is what Linux's virtio-mem driver plugs at a time, on x86
	// with 4 MiB the largest buddy block: the size the host can usefully
	// request is a multiple of it.
	SubBlock = 4 << 20
	// Step is what growth and shrinking are rounded to.
	Step = 128 << 20
	// growMin is the least the host plugs as the container crosses
	// memory.high; it plugs a quarter of what is plugged, if that is more.
	growMin = 256 << 20
	// idleReports is how many reports in a row, of more than half the
	// guest's memory available and its use not growing by more than
	// growingBy, make the host unplug what is not used.
	idleReports = 3
	growingBy   = 32 << 20
	// thrashRate is how fast, in bytes a second, the container may read
	// back pages that were reclaimed before the host takes the page cache
	// it holds for its working set rather than for room, and
	// thrashWindow, in nanoseconds, the least time that is measured over.
	// Linux's workingset_activate would count only refaults within what
	// the guest has now, never those of a working set larger than that,
	// which is what more memory is for.
	thrashRate   = 4 << 20
	thrashWindow = 500e6
	pageSize     = 4096
)

// Layout is how a guest of a container's memory boots: on Base, with up to
// Cap bytes to be plugged, or with all its memory if Cap is 0.
type Layout struct {
	Base, Cap uint64
}

// LayoutFor is the layout of a guest of limit bytes.
func LayoutFor(limit uint64) Layout {
	if limit < Base+MinGrowth {
		return Layout{Base: limit}
	}
	return Layout{Base: Base, Cap: CapFor(limit)}
}

// CapFor is the most a guest booted on Base may have plugged for a
// container of limit bytes.
func CapFor(limit uint64) uint64 {
	if limit <= Base {
		return 0
	}
	return (limit - Base) &^ (SubBlock - 1)
}

// Headroom is how far under the guest's MemTotal, past what the kernel
// keeps back, init holds the container's memory.high, so that there is
// room while more is plugged: for the kernel's own memory and init's, the
// page descriptors of what is plugged, a sixty-fourth of it, and the
// container's pages past memory.high. The kernel delays a task over
// memory.high by 64·f² seconds each time it returns to user space, f being
// how far over it is, and only once that is 10 ms: a writer whose pages
// cannot be reclaimed, as tmpfs's cannot without swap, goes about 3 % over
// before it is held.
func Headroom(memTotal uint64) uint64 { return 64<<20 + memTotal/10 }

// full reports whether a guest with memTotal bytes has about all it can
// for a container of limit bytes, the rest being what its kernel keeps:
// memory.high is then lifted, and memory.max holds the container.
func full(memTotal, limit uint64) bool { return memTotal+max(128<<20, memTotal/16) >= limit }

// High is the container's memory.high in a guest with memTotal bytes, of
// which the kernel keeps reserve from the container's pages, for a
// container of limit bytes: 0 for none, once the guest has as much as it
// can.
//
// The reserve grows as the guest does: memory plugged goes to the Movable
// zone, where a tmpfs or anonymous page is allocated first, and each zone
// under it keeps back from such pages a part of what is above it, 1/32 of
// it in Normal by default. Unless memory.high is held under it too, the
// container fills the guest before it crosses memory.high.
func High(memTotal, reserve, limit uint64) uint64 {
	h := Headroom(memTotal)
	if full(memTotal, limit) || memTotal <= h+reserve {
		return 0
	}
	return memTotal - h - reserve
}

// Report is what init reports of the guest's memory: MemTotal and
// MemAvailable as /proc/meminfo gives them, how many times the container
// has crossed memory.high, and how many of its pages it has read back
// after they were reclaimed, Thrash, at At nanoseconds of the guest's
// monotonic clock; At is 0 from an init that does not count them.
type Report struct {
	MemTotal, MemAvailable, High uint64
	Thrash                       uint64
	At                           int64
}

// Policy decides, from init's reports, how much the host asks the guest
// to have plugged. It is not safe for use from several goroutines.
type Policy struct {
	// Base is what the guest booted with, and Cap the most it requests.
	Base, Cap uint64

	lastHigh uint64
	idle     int
	// lastUsed is what the guest used at the last report, once there has
	// been one: a guest whose use grows is not idle, however much it has
	// available.
	lastUsed uint64
	reported bool
	// pressed is set when the container crossed memory.high while a plug
	// was on its way: the host plugs more once that plug is in, rather
	// than wait for the container to cross it again, as a fast writer
	// fills what the plug brings before it can.
	pressed bool
	// thrashing is set while the container reads back what was reclaimed
	// faster than thrashRate: its page cache, which MemAvailable counts,
	// is then what it works on, and reclaiming it is no room. thrash and
	// thrashAt are Thrash and At where the measure started.
	thrashing bool
	thrash    uint64
	thrashAt  int64
}

// Next is how much to request after report r, given what the device has
// plugged and requested, or false to leave the request as it is.
func (p *Policy) Next(r Report, plugged, requested uint64) (uint64, bool) {
	if requested > p.Cap {
		return p.Cap, true
	}
	crossed := r.High > p.lastHigh
	p.lastHigh = r.High
	p.measureThrash(r)
	used := r.MemTotal - min(r.MemAvailable, r.MemTotal)
	growing := p.reported && used > p.lastUsed+growingBy
	p.lastUsed, p.reported = used, true
	switch {
	case crossed:
		p.idle = 0
		// Grow unless what the guest holds could mostly be reclaimed, and
		// the container does not need it back, or there is no more to
		// plug; once a plug still on its way is in.
		p.pressed = false
		if r.MemAvailable >= 2*Headroom(r.MemTotal) && !p.thrashing || requested >= p.Cap {
			return 0, false
		}
		if plugged < requested {
			p.pressed = true
			return 0, false
		}
		return p.grow(plugged, requested), true
	case r.MemAvailable*2 > r.MemTotal && !growing && !p.thrashing:
		p.pressed = false
		if p.idle++; p.idle < idleReports {
			return 0, false
		}
		p.idle = 0
		// Keep what is used and a quarter more, past the base.
		used := r.MemTotal - r.MemAvailable
		want := uint64(0)
		if keep := used + used/4; keep > p.Base {
			want = min(p.Cap, roundUp(keep-p.Base, Step))
		}
		if want+Step <= requested {
			return want, true
		}
	default:
		p.idle = 0
	}
	return 0, false
}

// measureThrash updates thrashing from r, once thrashWindow has passed
// since the measure started.
func (p *Policy) measureThrash(r Report) {
	switch {
	case r.At == 0:
		return
	case p.thrashAt == 0 || r.At < p.thrashAt || r.Thrash < p.thrash:
		// The first count, or one from a guest that started again.
	case r.At-p.thrashAt < thrashWindow:
		return
	default:
		rate := float64(r.Thrash-p.thrash) * pageSize / (float64(r.At-p.thrashAt) / 1e9)
		p.thrashing = rate >= thrashRate
	}
	p.thrash, p.thrashAt = r.Thrash, r.At
}

// Plugged is how much to request once the guest has plugged what was
// requested, or false to leave the request as it is: more at once if the
// container crossed memory.high while that plug was on its way.
func (p *Policy) Plugged(plugged, requested uint64) (uint64, bool) {
	if !p.pressed || plugged < requested {
		return 0, false
	}
	p.pressed = false
	if requested >= p.Cap {
		return 0, false
	}
	return p.grow(plugged, requested), true
}

// grow is the request after a crossing: at least growMin more, or a
// quarter of what is plugged, rounded up to a step, up to the cap.
func (p *Policy) grow(plugged, requested uint64) uint64 {
	return min(p.Cap, requested+roundUp(max(growMin, plugged/4), Step))
}

func roundUp(n, to uint64) uint64 { return (n + to - 1) &^ (to - 1) }
