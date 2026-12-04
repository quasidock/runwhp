package boottrace

import (
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func reset(t *testing.T) {
	was := On
	On = true
	mu.Lock()
	events, notes = nil, nil
	mu.Unlock()
	t.Cleanup(func() { On = was })
}

func TestGuestStampsPlacedByStarted(t *testing.T) {
	reset(t)
	started := 100 * time.Millisecond
	Guest([]guestspec.Stamp{
		{Name: "main", NS: int64(40 * time.Millisecond)},
		{Name: guestspec.StampStarted, NS: int64(50 * time.Millisecond)},
		{Name: "exiting", NS: int64(53 * time.Millisecond)},
	}, started)
	at := map[string]time.Duration{}
	for _, e := range events {
		at[e.name] = e.start
	}
	want := map[string]time.Duration{
		"guest main":       90 * time.Millisecond,
		"guest started":    100 * time.Millisecond,
		"guest exiting":    103 * time.Millisecond,
		"guest clock zero": 50 * time.Millisecond,
	}
	for name, w := range want {
		if at[name] != w {
			t.Errorf("%s at %v, want %v", name, at[name], w)
		}
	}
}

func TestGuestWithoutStarted(t *testing.T) {
	reset(t)
	Guest([]guestspec.Stamp{{Name: "main", NS: 1}}, time.Second)
	if len(events) != 0 || len(notes) != 1 {
		t.Fatalf("events %v, notes %v: want none and a note", events, notes)
	}
}

func TestReportInOrder(t *testing.T) {
	reset(t)
	add(event{name: "second", start: 2 * time.Millisecond, end: 2 * time.Millisecond})
	add(event{name: "first", start: time.Millisecond, end: 3 * time.Millisecond, span: true})
	Note("a note")
	var b strings.Builder
	Report(&b)
	out := b.String()
	if i, j := strings.Index(out, "first"), strings.Index(out, "second"); i < 0 || j < i {
		t.Errorf("phases out of order:\n%s", out)
	}
	if !strings.Contains(out, "   2.000  first") || !strings.Contains(out, "[trace] a note") {
		t.Errorf("no span length or note:\n%s", out)
	}
}

func TestOffRecordsNothing(t *testing.T) {
	reset(t)
	On = false
	Mark("x")
	Span("y")()
	Note("z")
	if len(events) != 0 || len(notes) != 0 {
		t.Fatalf("recorded %v %v while off", events, notes)
	}
}
