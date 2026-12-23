//go:build linux

package main

import (
	"syscall"
	"time"

	"github.com/quasidock/runwhp/internal/guestproc"
)

// The guest's wall clock follows the host's: the host sends its time in
// Control.Time as init starts listening, every minute or so, and when the
// host wakes from sleep.
const (
	// clockWait bounds how long the process waits for the host's first
	// time, which comes as soon as init opens the control port: under
	// 1 ms, measured.
	clockWait = 500 * time.Millisecond
)

// adjtimex modes, from linux/timex.h.
const (
	adjSetOffset        = 0x0100
	adjOffsetSingleshot = 0x8001
)

// setClock brings the guest's clock to host, the host's time in nanoseconds
// since the epoch.
func setClock(host int64) {
	offset := time.Duration(host - time.Now().UnixNano())
	step, ok := guestproc.ClockAction(offset)
	if !ok {
		debugf("clock within %v of the host's", offset)
		return
	}
	var tx syscall.Timex
	if step {
		// ADJ_SETOFFSET adds the offset to the clock in one go; the
		// fraction must not be negative. It is in microseconds: ADJ_NANO
		// would set STA_NANO for good, and every later adjtimex would
		// report nanoseconds where programs expect microseconds.
		usec := offset.Microseconds()
		sec, frac := usec/1e6, usec%1e6
		if frac < 0 {
			sec, frac = sec-1, frac+1e6
		}
		tx.Modes = adjSetOffset
		tx.Time = syscall.Timeval{Sec: sec, Usec: frac}
	} else {
		tx.Modes = adjOffsetSingleshot
		tx.Offset = int64(offset / time.Microsecond)
	}
	if _, err := syscall.Adjtimex(&tx); err != nil {
		logf("setting the clock by %v: %v", offset, err)
		return
	}
	if step {
		debugf("stepped the clock by %v", offset)
	} else {
		debugf("slewing the clock by %v", offset)
	}
}
