// Package dirwatch tells of the changes made to files and directories on
// the host, under paths it watches, a batch at a time: what compose watch
// syncs into containers, or rebuilds them for.
package dirwatch

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

// Op is what happened to a path.
type Op int

const (
	// Changed is a path made, written, or moved in or over.
	Changed Op = iota
	// Removed is a path removed, or moved away.
	Removed
	// Rescan is a root of which Windows lost changes, having too many at
	// once: anything under it may have changed.
	Rescan
)

func (o Op) String() string {
	switch o {
	case Changed:
		return "changed"
	case Removed:
		return "removed"
	case Rescan:
		return "rescan"
	}
	return "?"
}

// Event is a change to the path Path, absolute, as Windows names it, under
// a root watched.
type Event struct {
	Path string
	Op   Op
}

// batcher gathers events until quiet has passed since the last, and hands
// them to emit, one batch at a time: events that come while emit runs wait
// for the next.
type batcher struct {
	quiet time.Duration
	emit  func([]Event)

	mu      sync.Mutex
	pending map[string]Event // by lower-cased path
	last    time.Time
	wake    chan struct{}
}

func newBatcher(quiet time.Duration, emit func([]Event)) *batcher {
	return &batcher{quiet: quiet, emit: emit, pending: map[string]Event{}, wake: make(chan struct{}, 1)}
}

// add records events. Of several for one path, the last counts, but a
// rescan stays one.
func (b *batcher) add(evs []Event) {
	if len(evs) == 0 {
		return
	}
	b.mu.Lock()
	for _, e := range evs {
		k := strings.ToLower(e.Path)
		if old, ok := b.pending[k]; ok && old.Op == Rescan {
			continue
		}
		b.pending[k] = e
	}
	b.last = time.Now()
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// run hands batches to emit until ctx is done.
func (b *batcher) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.wake:
		}
		for {
			b.mu.Lock()
			wait := b.quiet - time.Since(b.last)
			if len(b.pending) == 0 {
				b.mu.Unlock()
				break
			}
			if wait > 0 {
				b.mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				continue
			}
			evs := make([]Event, 0, len(b.pending))
			for _, e := range b.pending {
				evs = append(evs, e)
			}
			clear(b.pending)
			b.mu.Unlock()
			slices.SortFunc(evs, func(x, y Event) int { return strings.Compare(x.Path, y.Path) })
			b.emit(evs)
		}
	}
}

// under reports whether p is root or within it, as Windows compares names:
// without regard to case.
func under(p, root string) bool {
	if len(p) < len(root) || !strings.EqualFold(p[:len(root)], root) {
		return false
	}
	return len(p) == len(root) || p[len(root)] == '\\' || strings.HasSuffix(root, `\`)
}
