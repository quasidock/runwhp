// Package boottrace notes when each phase of a run happens, on one clock
// that starts as the process is created, and prints them as it ends, for
// RUNWHP_TRACE=boot. Off, each call costs a load and a branch.
package boottrace

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// On is whether RUNWHP_TRACE names boot.
var On = slices.Contains(strings.Split(os.Getenv("RUNWHP_TRACE"), ","), "boot")

type event struct {
	name       string
	start, end time.Duration // since the process was created; end is start for a point
	span       bool
}

var (
	mu     sync.Mutex
	events []event
	notes  []string
	// created is how long ago the process was created when the clock
	// since reads started.
	created = processAge()
)

// Now is the time since the process was created.
func Now() time.Duration {
	return since() + created
}

// Mark notes that the run reached name.
func Mark(name string) {
	if !On {
		return
	}
	at := Now()
	add(event{name: name, start: at, end: at})
}

// Span notes when name begins, and returns what notes its end.
func Span(name string) func() {
	if !On {
		return func() {}
	}
	start := Now()
	return func() { add(event{name: name, start: start, end: Now(), span: true}) }
}

// Note keeps a line to print after the phases.
func Note(line string) {
	if !On {
		return
	}
	mu.Lock()
	notes = append(notes, line)
	mu.Unlock()
}

// Guest places init's stamps among the host's: the one named
// guestspec.StampStarted was taken as init sent what the host read at
// started.
func Guest(stamps []guestspec.Stamp, started time.Duration) {
	if !On {
		return
	}
	var anchor int64 = -1
	for _, s := range stamps {
		if s.Name == guestspec.StampStarted {
			anchor = s.NS
		}
	}
	if anchor < 0 {
		Note("guest: no started stamp, so its steps cannot be placed")
		return
	}
	for _, s := range stamps {
		at := started + time.Duration(s.NS-anchor)
		add(event{name: "guest " + s.Name, start: at, end: at})
	}
	// The guest's clock starts as its kernel sets up timekeeping, some
	// way into the boot: what comes before is the kernel's unpacking and
	// early set-up.
	add(event{name: "guest clock zero", start: started - time.Duration(anchor), end: started - time.Duration(anchor)})
}

func add(e event) {
	mu.Lock()
	events = append(events, e)
	mu.Unlock()
}

// Report prints the phases, in the order they began, with how long after
// the previous one each began, and the notes.
func Report(w io.Writer) {
	if !On {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	end := Now()
	slices.SortStableFunc(events, func(a, b event) int { return int(a.start - b.start) })
	fmt.Fprintf(w, "[trace] %9s %8s %8s  %s\n", "at ms", "+ms", "took ms", "phase")
	var prev time.Duration
	for _, e := range events {
		took := ""
		if e.span {
			took = ms(e.end - e.start)
		}
		fmt.Fprintf(w, "[trace] %9s %8s %8s  %s\n", ms(e.start), ms(e.start-prev), took, e.name)
		prev = e.start
	}
	fmt.Fprintf(w, "[trace] %9s %8s %8s  %s\n", ms(end), ms(end-prev), "", "report")
	for _, n := range notes {
		fmt.Fprintf(w, "[trace] %s\n", n)
	}
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%.3f", float64(d)/float64(time.Millisecond))
}
