package build

import (
	"context"
	"sync"

	"github.com/quasidock/runwhp/internal/buildcache"
)

// Group is what builds run at once share: the workers that boot their
// guests, their progress, numbered as one build's, and the steps they run,
// so that a step several of them have, as services built from one
// Dockerfile do, runs once, as BuildKit merges equal steps. The builds are
// of one store, and size their guests alike.
type Group struct {
	pool     *pool
	progress *Progress

	mu    sync.Mutex
	steps map[string]*groupStep // by key: under way, or done
}

// groupStep is a step a build of the group runs, or ran.
type groupStep struct {
	done  chan struct{} // closed once it has ended
	ok    bool
	entry buildcache.Entry
}

// NewGroup is a group whose guests w boots, and up to workers in all if w
// is a Forker, with its builds' progress on p, nil for none.
func NewGroup(w Worker, workers int, p *Progress) *Group {
	if p == nil {
		p = NewProgress(nil, nil)
	}
	return &Group{pool: newPool(w, workers), progress: p, steps: map[string]*groupStep{}}
}

// Progress is where the group's builds print, for vertices of their
// callers' own.
func (g *Group) Progress() *Progress { return g.progress }

// Close ends the workers the group forked, once its builds have ended.
func (g *Group) Close() error { return g.pool.close() }

// join finds the step of key in the group. One done, or once done if it is
// under way, gives its entry. Otherwise the step is the caller's to run,
// and end tells how it went; another that waited then runs one that failed
// itself.
func (g *Group) join(ctx context.Context, key string) (entry buildcache.Entry, found bool, end func(e buildcache.Entry, ok bool), err error) {
	for {
		g.mu.Lock()
		s := g.steps[key]
		if s == nil {
			s = &groupStep{done: make(chan struct{})}
			g.steps[key] = s
			g.mu.Unlock()
			return entry, false, func(e buildcache.Entry, ok bool) {
				g.mu.Lock()
				s.entry, s.ok = e, ok
				if !ok {
					delete(g.steps, key)
				}
				g.mu.Unlock()
				close(s.done)
			}, nil
		}
		g.mu.Unlock()
		select {
		case <-s.done:
			if s.ok {
				return s.entry, true, nil, nil
			}
		case <-ctx.Done():
			return entry, false, nil, ctx.Err()
		}
	}
}
