package main

import (
	"sync"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// trace keeps when init reached each step of the boot, with Spec.Trace,
// which the host places on its own clock by the stamp named
// guestspec.StampStarted.
var trace struct {
	mu     sync.Mutex
	on     bool
	stamps []guestspec.Stamp
}

// monotonic is the guest's monotonic clock, in nanoseconds.
func monotonic() int64 {
	var ts unix.Timespec
	unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return ts.Nano()
}

// stamp notes that init reached name, if tracing.
func stamp(name string) {
	if !trace.on {
		return
	}
	stampAt(name, monotonic())
}

func stampAt(name string, ns int64) {
	trace.mu.Lock()
	trace.stamps = append(trace.stamps, guestspec.Stamp{Name: name, NS: ns})
	trace.mu.Unlock()
}

// traced is the stamps so far.
func traced() []guestspec.Stamp {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return append([]guestspec.Stamp(nil), trace.stamps...)
}
