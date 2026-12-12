package dirwatch

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestBatcherWaitsForQuiet(t *testing.T) {
	var mu sync.Mutex
	var got [][]Event
	var at []time.Time
	b := newBatcher(100*time.Millisecond, func(evs []Event) {
		mu.Lock()
		got = append(got, evs)
		at = append(at, time.Now())
		mu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.run(ctx)
	start := time.Now()
	// A change every 40 ms for 200 ms is one batch, 100 ms after the last.
	for i := 0; i < 6; i++ {
		b.add([]Event{{Path: `C:\p\a`, Op: Changed}})
		time.Sleep(40 * time.Millisecond)
	}
	b.add([]Event{{Path: `C:\p\B`, Op: Removed}, {Path: `C:\p\b`, Op: Changed}})
	last := time.Now()
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("%d batches, want 1: %v", len(got), got)
	}
	want := []Event{{Path: `C:\p\a`, Op: Changed}, {Path: `C:\p\b`, Op: Changed}}
	if len(got[0]) != len(want) || got[0][0] != want[0] || got[0][1] != want[1] {
		t.Errorf("batch %v, want %v", got[0], want)
	}
	if d := at[0].Sub(last); d < 90*time.Millisecond || d > 250*time.Millisecond {
		t.Errorf("batch came %v after the last change (%v after the first), want about 100 ms", d, at[0].Sub(start))
	}
}

func TestBatcherHoldsWhileEmitting(t *testing.T) {
	release := make(chan struct{})
	batches := make(chan []Event, 4)
	b := newBatcher(10*time.Millisecond, func(evs []Event) {
		batches <- evs
		<-release
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.run(ctx)
	b.add([]Event{{Path: `C:\a`}})
	first := <-batches
	// Changes while the first batch is handled wait for it.
	b.add([]Event{{Path: `C:\b`}})
	b.add([]Event{{Path: `C:\c`}})
	select {
	case evs := <-batches:
		t.Fatalf("second batch %v while the first was handled", evs)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	second := <-batches
	if len(first) != 1 || len(second) != 2 {
		t.Errorf("batches %v and %v", first, second)
	}
}

func TestBatcherKeepsRescan(t *testing.T) {
	batches := make(chan []Event, 1)
	b := newBatcher(time.Millisecond, func(evs []Event) { batches <- evs })
	b.add([]Event{{Path: `C:\r`, Op: Rescan}, {Path: `C:\r`, Op: Changed}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.run(ctx)
	if evs := <-batches; len(evs) != 1 || evs[0].Op != Rescan {
		t.Errorf("batch %v, want the rescan", evs)
	}
}

func TestUnder(t *testing.T) {
	for _, c := range []struct {
		p, root string
		want    bool
	}{
		{`C:\p\src`, `C:\p\src`, true},
		{`C:\p\SRC\a.txt`, `C:\p\src`, true},
		{`C:\p\src2`, `C:\p\src`, false},
		{`C:\p`, `C:\p\src`, false},
		{`C:\x`, `C:\`, true},
	} {
		if got := under(c.p, c.root); got != c.want {
			t.Errorf("under(%q, %q) = %v", c.p, c.root, got)
		}
	}
}
