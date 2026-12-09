package main

import (
	"bytes"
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

// setGrowLimit records the container's memory, which setLimits has made
// its memory.max, and has the watcher hold memory.high under it.
func setGrowLimit(limit uint64) {
	growLimit.Store(limit)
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

// watchGrowth holds the container's memory.high and reports the guest's
// memory until stop is closed. It does nothing in a guest that does not
// grow.
func watchGrowth(ctl *controller, mem *memFiles, stop <-chan struct{}) {
	if growLimit.Load() == 0 || cgroup == nil || mem == nil {
		return
	}
	g := cgroup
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
	crossings := func() uint64 {
		n, _ := unix.Pread(events, buf, 0)
		for _, line := range bytes.Split(buf[:max(n, 0)], []byte("\n")) {
			if v, ok := bytes.CutPrefix(line, []byte("high ")); ok {
				c, _ := strconv.ParseUint(string(v), 10, 64)
				return c
			}
		}
		return 0
	}
	const (
		// pressedPoll is how often memory is looked at for a while after a
		// crossing, so that memory.high follows what is plugged at once.
		pressedPoll = 20 * time.Millisecond
		pressedFor  = 2 * time.Second
	)
	var held, limit uint64
	heldSet := false
	last := crossings()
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
		if l := growLimit.Load(); l != limit || !heldSet || memplug.High(total, l) != held {
			limit, held, heldSet = l, memplug.High(total, l), true
			v := "max"
			if held > 0 {
				v = strconv.FormatUint(held, 10)
			}
			if _, err := high.WriteString(v); err != nil {
				logf("writing %s to memory.high: %v", v, err)
			}
		}
		now := time.Now()
		if c := crossings(); c > last || now.Sub(reported) >= guestspec.MemoryReportPeriod {
			if c > last {
				pressed = now
			}
			last, reported = c, now
			ctl.send(guestspec.Event{Memory: &guestspec.MemoryReport{MemTotal: total, MemAvailable: mi["MemAvailable"], High: c}})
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
