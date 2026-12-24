package vm

import (
	"testing"
	"time"
)

// TestYielder gives a guest loads, in processors, each for a time, and
// checks when it gives way.
func TestYielder(t *testing.T) {
	type phase struct {
		load float64
		d    time.Duration
		low  bool // at its end
	}
	for name, phases := range map[string][]phase{
		"idle":                   {{0, 10 * time.Second, false}},
		"half a processor":       {{0.5, 10 * time.Second, false}},
		"busy":                   {{1, 250 * time.Millisecond, false}, {1, 500 * time.Millisecond, true}, {16, 5 * time.Second, true}},
		"a short burst":          {{0, 3 * time.Second, false}, {4, 250 * time.Millisecond, false}, {0, 3 * time.Second, false}},
		"bursts":                 {{4, 250 * time.Millisecond, false}, {0, 250 * time.Millisecond, false}, {4, 250 * time.Millisecond, false}, {0, 250 * time.Millisecond, false}},
		"done":                   {{4, time.Second, true}, {0, 750 * time.Millisecond, true}, {0, 500 * time.Millisecond, false}},
		"a pause between builds": {{4, time.Second, true}, {0, 500 * time.Millisecond, true}, {4, time.Second, true}},
		// Next to nothing is left for it: it gets its turn again.
		"starved": {{16, 2 * time.Second, true}, {0.1, 1250 * time.Millisecond, false}, {8, time.Second, true}},
	} {
		var y yielder
		now, cpu := time.Unix(100, 0), time.Duration(0)
		low, next := y.sample(now, cpu)
		for i, p := range phases {
			for end := now.Add(p.d); now.Before(end); {
				step := min(next, end.Sub(now))
				now, cpu = now.Add(step), cpu+time.Duration(p.load*float64(step))
				low, next = y.sample(now, cpu)
				if next != yieldPeriod && next != yieldRest {
					t.Fatalf("%s: the next look is in %v", name, next)
				}
			}
			if low != p.low {
				t.Errorf("%s: gives way after phase %d, of load %g: %v, want %v", name, i, p.load, low, p.low)
			}
		}
	}
	// One that does nothing is looked at less.
	var y yielder
	y.sample(time.Unix(100, 0), 0)
	if _, next := y.sample(time.Unix(101, 0), time.Millisecond); next != yieldRest {
		t.Errorf("an idle guest is looked at again in %v", next)
	}
}
