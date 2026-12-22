package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/quasidock/runwhp/internal/buildtrace"
)

// Forker is a Worker that can make more workers, each running its guests
// beside the others': a process runs one guest at a time, so each is a
// process of its own. A worker Fork made is closed, as an io.Closer, when
// the build is done with it.
type Forker interface {
	Fork(ctx context.Context) (Worker, error)
}

// pool lends a build's workers out, one to a stage at a time, forking more
// as they are wanted, up to max.
type pool struct {
	fork Forker // nil if the first worker cannot fork

	mu      sync.Mutex
	free    []Worker
	forked  []Worker
	n, max  int
	changed chan struct{} // closed when a worker is given back
	forkErr error         // why forking failed, which stops it
}

func newPool(w Worker, max int) *pool {
	p := &pool{free: []Worker{w}, n: 1, max: max, changed: make(chan struct{})}
	p.fork, _ = w.(Forker)
	if p.fork == nil || p.max < 1 {
		p.max = 1
	}
	return p
}

// get takes a free worker, or forks one, or waits for one to be given back.
func (p *pool) get(ctx context.Context) (Worker, error) {
	for {
		w, ok, wait := p.take(ctx)
		if ok {
			return w, nil
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// tryGet takes a free worker, or forks one, if it can at once.
func (p *pool) tryGet(ctx context.Context) (Worker, bool) {
	w, ok, _ := p.take(ctx)
	return w, ok
}

// take takes a free worker or forks one; failing both, it returns what to
// wait on for a worker to come back.
func (p *pool) take(ctx context.Context) (Worker, bool, <-chan struct{}) {
	p.mu.Lock()
	if len(p.free) > 0 {
		w := p.free[0]
		p.free = p.free[1:]
		p.mu.Unlock()
		return w, true, nil
	}
	if p.n >= p.max || p.forkErr != nil {
		wait := p.changed
		p.mu.Unlock()
		return nil, false, wait
	}
	p.n++
	p.mu.Unlock()
	rec := buildtrace.Begin("fork")
	w, err := p.fork.Fork(ctx)
	if err != nil {
		rec.Note("error", err)
	}
	rec.End()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		// The build goes on with the workers it has.
		p.n--
		if ctx.Err() == nil {
			p.forkErr = err
			p.max = p.n
		}
		return nil, false, p.changed
	}
	p.forked = append(p.forked, w)
	return w, true, nil
}

// put gives w back.
func (p *pool) put(w Worker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.free = append(p.free, w)
	close(p.changed)
	p.changed = make(chan struct{})
}

// close closes the workers forked.
func (p *pool) close() error {
	p.mu.Lock()
	forked := p.forked
	p.forked = nil
	p.mu.Unlock()
	var errs []error
	for _, w := range forked {
		if c, ok := w.(io.Closer); ok {
			if err := c.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// deps are the stages s waits for: its base, and those it copies or
// mounts from.
func (s *stage) deps() []*stage {
	var out []*stage
	if s.base != nil {
		out = append(out, s.base)
	}
	for _, c := range s.commands {
		out = append(out, c.stages()...)
	}
	return out
}

// dispatchAll builds the reachable stages: one after another with one
// worker, or each as soon as the stages it needs are built, on a worker of
// its own, with more.
func (b *builder) dispatchAll(ctx context.Context) error {
	var run []*stage
	for _, s := range b.stages {
		if s.reachable {
			run = append(run, s)
		}
	}
	if b.pool.max <= 1 || len(run) == 1 {
		for _, s := range run {
			w, err := b.pool.get(ctx)
			if err != nil {
				return err
			}
			s.w = w
			err = b.dispatchStage(ctx, s)
			b.pool.put(w)
			if err != nil {
				return err
			}
		}
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(map[*stage]chan struct{}, len(run))
	for _, s := range run {
		done[s] = make(chan struct{})
	}
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	for _, s := range run {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := func() error {
				rec := buildtrace.Begin("stage " + s.name)
				defer rec.End()
				end := rec.Span("deps")
				for _, d := range s.deps() {
					select {
					case <-done[d]:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				end()
				end = rec.Span("worker")
				w, err := b.pool.get(ctx)
				end()
				if err != nil {
					return err
				}
				defer b.pool.put(w)
				s.w = w
				return b.dispatchStage(ctx, s)
			}()
			if err != nil {
				// The first stage to fail says why; the others stop.
				once.Do(func() {
					first = err
					cancel()
				})
				return
			}
			close(done[s])
		}()
	}
	wg.Wait()
	return first
}

// leaseCaches holds the cache volumes p mounts until the function it
// returns is called: a volume is one guest's at a time, and stages, and
// other builds, may run steps at once. It waits for those others have,
// until ctx ends, and says so in the step's output. Taken in order of their
// IDs, no two steps wait on each other.
func (b *builder) leaseCaches(ctx context.Context, p *Process) (release func(), err error) {
	if p == nil {
		return func() {}, nil
	}
	var held []func()
	release = func() {
		for _, r := range held {
			r()
		}
	}
	var mounts []*Mount
	for i := range p.Mounts {
		if m := &p.Mounts[i]; m.Kind == "cache" {
			mounts = append(mounts, m)
		}
	}
	// Private ones last, as they take what volumes are left, and wait for
	// none.
	slices.SortStableFunc(mounts, func(a, b *Mount) int {
		if a.Private != b.Private {
			if b.Private {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	for i, m := range mounts {
		if i > 0 && mounts[i-1].ID == m.ID && !m.Private {
			continue
		}
		var r func()
		if m.Private {
			r, err = b.leasePrivate(m)
		} else if m.VolumeRoot != "" {
			r, err = b.leaseSeeded(ctx, m.ID)
		} else {
			r, err = b.cache.LockVolume(ctx, m.ID, func() {
				if p.Output != nil {
					fmt.Fprintf(p.Output, "waiting for cache mount %s, in use by another step\n", cmpOr(m.CacheID, m.ID))
				}
			})
		}
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, r)
	}
	return release, nil
}

// leasePrivate holds the first volume of a sharing=private cache mount that
// no other step has, the mount's own or one beside it, and has m mount it.
// Later steps find the volumes, and what is in them, again.
func (b *builder) leasePrivate(m *Mount) (func(), error) {
	for n := 0; ; n++ {
		id := m.ID
		if n > 0 {
			id = fmt.Sprintf("%s-p%d", m.ID, n)
		}
		r, ok, err := b.cache.TryLockVolume(id)
		if err != nil {
			return nil, err
		}
		if ok {
			m.ID = id
			return r, nil
		}
	}
}

// leaseSeeded holds a volume of the build's own, which only its stages
// share.
func (b *builder) leaseSeeded(ctx context.Context, id string) (func(), error) {
	return lockIn(ctx, &b.seededHeld, id)
}

// lockLayer holds the layer diffID against the group's other fetches of it
// until release is called.
func (g *Group) lockLayer(ctx context.Context, diffID string) (release func(), err error) {
	return lockIn(ctx, &g.fetching, diffID)
}

// lockIn holds key's lock in m, a chan struct{}, waiting until ctx ends.
func lockIn(ctx context.Context, m *sync.Map, key string) (release func(), err error) {
	v, _ := m.LoadOrStore(key, make(chan struct{}, 1))
	held := v.(chan struct{})
	select {
	case held <- struct{}{}:
		return func() { <-held }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// liveSource is a root that a worker of its own opens while the step that
// copies from it boots: COPY --from's source, read as the step copies,
// with nothing spooled.
type liveSource struct {
	ready chan struct{}
	r     SourceRoot
	err   error
}

// openLive starts opening layers on w.
func openLive(ctx context.Context, w Worker, layers []string) *liveSource {
	l := &liveSource{ready: make(chan struct{})}
	go func() {
		defer close(l.ready)
		l.r, l.err = w.Open(ctx, layers)
		if l.err != nil {
			l.err = fmt.Errorf("opening the root copied from: %w", l.err)
		}
	}()
	return l
}

func (l *liveSource) root(ctx context.Context) (rootSource, error) {
	select {
	case <-l.ready:
	case <-ctx.Done():
		return rootSource{}, ctx.Err()
	}
	if l.err != nil {
		return rootSource{}, l.err
	}
	return rootSource{l.r}, nil
}

func (l *liveSource) glob(ctx context.Context, pattern string) ([]string, error) {
	r, err := l.root(ctx)
	if err != nil {
		return nil, err
	}
	return r.glob(ctx, pattern)
}

func (l *liveSource) stat(ctx context.Context, p string) (srcStat, error) {
	r, err := l.root(ctx)
	if err != nil {
		return srcStat{}, err
	}
	return r.stat(ctx, p)
}

func (l *liveSource) walk(ctx context.Context, p string, fn walkFunc) error {
	r, err := l.root(ctx)
	if err != nil {
		return err
	}
	return r.walk(ctx, p, fn)
}

// close waits for the open to end, and closes the root.
func (l *liveSource) close() {
	<-l.ready
	if l.r != nil {
		l.r.Close()
	}
}
