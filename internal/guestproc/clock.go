package guestproc

import "time"

const (
	// clockIgnore is an offset too small to act on, about what the message
	// takes to arrive.
	clockIgnore = time.Millisecond
	// clockSlew is the largest offset slewed rather than stepped. Linux and
	// FreeBSD slew at 500 µs a second, so this much is made up in 40 s,
	// within the host's period.
	clockSlew = 20 * time.Millisecond
)

// ClockAction decides what to do about the guest's clock being offset
// behind the host's (negative when it is ahead): nothing, slew it by
// offset, or step it by offset.
func ClockAction(offset time.Duration) (step bool, ok bool) {
	abs := offset
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs < clockIgnore:
		return false, false
	case abs <= clockSlew:
		return false, true
	default:
		return true, true
	}
}
