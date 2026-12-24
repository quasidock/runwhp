package vm

import "time"

// A guest that keeps the host's processors busy gives way to others: its
// vCPUs' threads run one priority step below the usual. Windows then starts
// another guest, or a program, at once, where beside vCPUs of its own
// priority each wake of a halted vCPU waits for one's time slice to end, and
// a boot has hundreds. The whole guest gives way, not a vCPU alone, as one
// that waits for a lock would otherwise keep from the processor the one that
// has it.
//
// What a guest uses tells: about a processor for busyFor is busy, and under
// half of one for idleFor is not. So one that gives way and is then left
// next to nothing by the host's own programs has its usual priority again
// for a while: it is slowed down, not starved.
const (
	busyLoad = 0.9
	idleLoad = 0.5
	busyFor  = 500 * time.Millisecond
	idleFor  = time.Second

	// yieldPeriod is how often a guest that does something is looked at,
	// and yieldRest one that does next to nothing, under restLoad.
	yieldPeriod = 250 * time.Millisecond
	yieldRest   = time.Second
	restLoad    = 0.2
)

// yielder decides whether a guest gives way from the processor time it has
// had.
type yielder struct {
	at    time.Time
	cpu   time.Duration
	since time.Time // since when it has been as it would have to be to change
	low   bool
}

// sample takes the processor time the guest has had by now, and returns
// whether it gives way from now on and when to look next.
func (y *yielder) sample(now time.Time, cpu time.Duration) (low bool, next time.Duration) {
	was, had := y.at, y.cpu
	y.at, y.cpu = now, cpu
	if was.IsZero() || !now.After(was) {
		return y.low, yieldPeriod
	}
	load := float64(cpu-had) / float64(now.Sub(was))
	turning, after := load >= busyLoad, busyFor
	if y.low {
		turning, after = load < idleLoad, idleFor
	}
	switch {
	case !turning:
		y.since = time.Time{}
	case y.since.IsZero():
		y.since = was
		fallthrough
	default:
		if now.Sub(y.since) >= after {
			y.low, y.since = !y.low, time.Time{}
		}
	}
	if load < restLoad && !y.low {
		return y.low, yieldRest
	}
	return y.low, yieldPeriod
}
