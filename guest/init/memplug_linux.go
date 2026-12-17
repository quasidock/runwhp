package main

import (
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/memplug"
)

// In a guest that boots on less than the container's memory and has the
// rest plugged as it needs it, init holds the container's memory.high a
// little under the guest's MemTotal: as the container crosses it, the
// kernel throttles and reclaims rather than running out, and init tells
// the host, which plugs more at once. The container's memory.max is its
// memory, as Docker's is.

// growLimit is the container's memory in a guest that grows, as the host
// last set it, or 0 in any other guest.
var growLimit atomic.Uint64

// growWake is the eventfd that wakes the watcher while it runs, or -1.
var (
	growMu   sync.Mutex
	growWake = -1
)

// overcommit is /proc/sys/vm/overcommit_memory, opened as init starts, or
// nil. In a guest that grows, init sets it to 1, always: Linux's default
// heuristic refuses a mapping larger than all the guest has now, 256 MiB
// at first, where the container may have gigabytes, as a JVM's heap of
// 1 GiB committed at once, which Kafka's images start with. The
// container's memory.max holds it instead, as Docker's limit does.
var (
	overcommit     *os.File
	overcommitOnce sync.Once
)

// setGrowLimit records the container's memory, which setLimits has made
// its memory.max, and has the watcher hold memory.high under it.
func setGrowLimit(limit uint64) {
	growLimit.Store(limit)
	if limit > 0 {
		overcommitOnce.Do(func() {
			if overcommit == nil {
				return
			}
			if _, err := overcommit.WriteAt([]byte("1"), 0); err != nil {
				logf("setting overcommit_memory: %v", err)
			}
		})
	}
	wakeGrowth()
}

// shrinking is set when the host takes memory back, until the watcher has
// seen it.
var shrinking atomic.Bool

// followShrink has the watcher follow MemTotal closely as the host takes
// memory back: memory.high held for what the guest had would otherwise
// stay over what it has for up to MemoryReportPeriod, and a container
// filling memory meanwhile would cross it only once the guest ran out.
func followShrink() {
	shrinking.Store(true)
	wakeGrowth()
}

func wakeGrowth() {
	growMu.Lock()
	defer growMu.Unlock()
	if growWake >= 0 {
		one := [8]byte{1}
		unix.Write(growWake, one[:])
	}
}

// watchGrowth holds the pod's memory.high, over the container's and its
// members', and reports the guest's memory until stop is closed. It does
// nothing in a guest that does not grow.
func watchGrowth(ctl *controller, mem *memFiles, stop <-chan struct{}) {
	if growLimit.Load() == 0 || pod == nil || mem == nil || asMember {
		return
	}
	g := pod
	high, err := g.open("memory", "memory.high", true)
	if err != nil {
		logf("opening memory.high: %v", err)
		return
	}
	defer high.Close()
	events, err := unix.Openat(int(g.dir.Fd()), "memory.events", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		logf("opening memory.events: %v", err)
		return
	}
	defer unix.Close(events)
	// stat is memory.stat, for how much the container thrashes, or -1.
	stat, err := unix.Openat(int(g.dir.Fd()), "memory.stat", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		logf("opening memory.stat: %v", err)
		stat = -1
	} else {
		defer unix.Close(stat)
	}
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		logf("making an eventfd: %v", err)
		return
	}
	growMu.Lock()
	growWake = wake
	growMu.Unlock()
	done := make(chan struct{})
	defer func() {
		close(done)
		growMu.Lock()
		growWake = -1
		growMu.Unlock()
		unix.Close(wake)
	}()
	go func() {
		select {
		case <-stop:
			wakeGrowth()
		case <-done:
		}
	}()

	buf := make([]byte, 512)
	// counts reads memory.events: how many times the container has crossed
	// memory.high, how many of its processes an OOM killer has killed, and
	// how many times its own limit has.
	counts := func() (high, kills, ooms uint64) {
		n, _ := unix.Pread(events, buf, 0)
		data := buf[:max(n, 0)]
		return memplug.Counter(data, "high"), memplug.Counter(data, "oom_kill"), memplug.Counter(data, "oom")
	}
	statBuf := make([]byte, 8192)
	// thrash reads how many of the container's pages it has read back
	// after they were reclaimed, and when, or 0 and 0.
	thrash := func() (uint64, int64) {
		if stat < 0 {
			return 0, 0
		}
		n, _ := unix.Pread(stat, statBuf, 0)
		data := statBuf[:max(n, 0)]
		var ts unix.Timespec
		unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
		return memplug.Counter(data, "workingset_refault_file") + memplug.Counter(data, "workingset_refault_anon"), ts.Nano()
	}
	const (
		// pressedPoll is how often memory is looked at for a while after a
		// crossing, after the host says it takes memory back, and after
		// MemTotal changes, so that memory.high follows what is plugged at
		// once.
		pressedPoll = 20 * time.Millisecond
		pressedFor  = 2 * time.Second
	)
	var lastTotal uint64
	// reserve is what the kernel keeps back from the container's pages,
	// which changes as the guest's zones grow.
	var held, limit, reserve, reserveAt uint64
	heldSet := false
	last, lastKills, lastOOMs := counts()
	var pressed, reported time.Time
	fds := []unix.PollFd{{Fd: int32(events), Events: unix.POLLPRI}, {Fd: int32(wake), Events: unix.POLLIN}}
	for {
		select {
		case <-stop:
			return
		default:
		}
		data, err := read(mem.meminfo)
		if err != nil {
			logf("reading meminfo: %v", err)
			return
		}
		mi := parseMeminfo(data)
		total := mi["MemTotal"]
		if total != reserveAt {
			if zones, err := read(mem.zoneinfo); err == nil {
				reserve, reserveAt = memplug.Reserve(zones), total
			}
		}
		if l := growTotal(); l != limit || !heldSet || memplug.High(total, reserve, l) != held {
			limit, held, heldSet = l, memplug.High(total, reserve, l), true
			v := "max"
			if held > 0 {
				v = strconv.FormatUint(held, 10)
			}
			if _, err := high.WriteString(v); err != nil {
				logf("writing %s to memory.high: %v", v, err)
			}
		}
		now := time.Now()
		if shrinking.Swap(false) || total != lastTotal {
			pressed = now
		}
		lastTotal = total
		c, kills, ooms := counts()
		oom := ""
		if kills > lastKills {
			// A kill with no OOM of the container's own limit is the
			// guest's: it ran out of memory.
			zones, _ := read(mem.zoneinfo)
			oom = memplug.OOMSummary(ooms == lastOOMs, zones, data)
			logf("memory: an OOM kill: %s", oom)
		}
		lastKills, lastOOMs = kills, ooms
		if c > last || oom != "" || now.Sub(reported) >= guestspec.MemoryReportPeriod {
			if c > last {
				pressed = now // the host plugs more
			}
			last, reported = c, now
			pages, at := thrash()
			ctl.send(guestspec.Event{Memory: &guestspec.MemoryReport{MemTotal: total, MemAvailable: mi["MemAvailable"], High: c, OOM: oom, Thrash: pages, At: at}})
		}
		wait := guestspec.MemoryReportPeriod
		if now.Sub(pressed) < pressedFor {
			wait = pressedPoll
		}
		fds[0].Revents, fds[1].Revents = 0, 0
		unix.Poll(fds, int(wait/time.Millisecond))
		if fds[1].Revents&unix.POLLIN != 0 {
			var b [8]byte
			unix.Read(wake, b[:])
		}
	}
}
