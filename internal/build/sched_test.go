package build

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// forkState is what a forking fake's workers share.
type forkState struct {
	t       *testing.T
	delay   time.Duration
	failFor error // Fork fails with it, if set

	mu                  sync.Mutex
	forks, closed       int
	onClose             func() // a worker closing
	running, maxRunning int
}

// forkingWorker is a fakeWorker that can fork, each fork running its steps
// beside the others', and that fails a test that has it run two guests at
// once, as a process cannot.
type forkingWorker struct {
	*fakeWorker
	st   *forkState
	busy atomic.Bool
}

func (w *forkingWorker) Fork(ctx context.Context) (Worker, error) {
	if w.st.failFor != nil {
		return nil, w.st.failFor
	}
	w.st.mu.Lock()
	w.st.forks++
	w.st.mu.Unlock()
	return &forkingWorker{fakeWorker: w.fakeWorker, st: w.st}, nil
}

func (w *forkingWorker) Close() error {
	w.st.mu.Lock()
	w.st.closed++
	if w.st.onClose != nil {
		w.st.onClose()
	}
	w.st.mu.Unlock()
	return nil
}

// guest runs f as the worker's one guest.
func (w *forkingWorker) guest(f func()) {
	if !w.busy.CompareAndSwap(false, true) {
		w.st.t.Error("a worker ran two guests at once")
		return
	}
	defer w.busy.Store(false)
	w.st.mu.Lock()
	w.st.running++
	w.st.maxRunning = max(w.st.maxRunning, w.st.running)
	w.st.mu.Unlock()
	time.Sleep(w.st.delay)
	f()
	w.st.mu.Lock()
	w.st.running--
	w.st.mu.Unlock()
}

func (w *forkingWorker) Step(ctx context.Context, s *Step) (l Layer, err error) {
	w.guest(func() { l, err = w.fakeWorker.Step(ctx, s) })
	return l, err
}

func (w *forkingWorker) Open(ctx context.Context, layers []string) (r SourceRoot, err error) {
	if !w.busy.CompareAndSwap(false, true) {
		w.st.t.Error("a worker opened a root while running a guest")
	} else {
		w.busy.Store(false)
	}
	return w.fakeWorker.Open(ctx, layers)
}

const stagesDockerfile = `FROM alpine:3.20 AS a
RUN make a
FROM alpine:3.20 AS b
RUN make b
FROM b AS c
RUN make c
FROM alpine:3.20
COPY --from=a /a /a
COPY --from=c /c /c
RUN check
`

// stagesWorker is a fake worker whose roots copied from have /a and /c.
func stagesWorker() *fakeWorker {
	w := newFakeWorker()
	w.source = newFakeRoot()
	w.source.files["/a"] = &fakeFile{mode: 0o644, data: "a"}
	w.source.files["/c"] = &fakeFile{mode: 0o644, data: "c"}
	return w
}

func buildWith(t *testing.T, w Worker, workers int, dockerfile string) (*Result, error) {
	t.Helper()
	var out strings.Builder
	now := func() time.Time { return time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC) }
	return Build(context.Background(), w, newMemCache(), Options{Dockerfile: []byte(dockerfile), NoCache: true, Workers: workers, Now: now, Progress: NewProgress(&lockedBuilder{b: &out}, now)})
}

type lockedBuilder struct {
	mu sync.Mutex
	b  *strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func TestParallelStages(t *testing.T) {
	serial, err := buildWith(t, stagesWorker(), 1, stagesDockerfile)
	if err != nil {
		t.Fatal(err)
	}
	st := &forkState{t: t, delay: 30 * time.Millisecond}
	w := &forkingWorker{fakeWorker: stagesWorker(), st: st}
	res, err := buildWith(t, w, 4, stagesDockerfile)
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != serial.ID {
		t.Errorf("the image built at once is %s, one stage at a time %s", res.ID, serial.ID)
	}
	if st.maxRunning < 2 {
		t.Errorf("at most %d guests ran at once; stages a and b should have", st.maxRunning)
	}
	if st.forks == 0 || st.forks > 3 {
		t.Errorf("%d workers forked, want 1 to 3", st.forks)
	}
	if st.closed != st.forks {
		t.Errorf("%d of %d forked workers closed", st.closed, st.forks)
	}
}

func TestParallelStageFails(t *testing.T) {
	st := &forkState{t: t, delay: 10 * time.Millisecond}
	w := &forkingWorker{fakeWorker: stagesWorker(), st: st}
	w.fail = "make c"
	_, err := buildWith(t, w, 4, stagesDockerfile)
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 3 {
		t.Fatalf("the build failed with %v, want stage c's exit code 3", err)
	}
	var le *LocatedError
	if !errors.As(err, &le) || le.Line != 6 {
		t.Errorf("the error is not located at RUN make c, line 6: %v", err)
	}
	if st.closed != st.forks {
		t.Errorf("%d of %d forked workers closed", st.closed, st.forks)
	}
}

func TestForkFails(t *testing.T) {
	serial, err := buildWith(t, stagesWorker(), 1, stagesDockerfile)
	if err != nil {
		t.Fatal(err)
	}
	st := &forkState{t: t, failFor: errors.New("no workers here")}
	w := &forkingWorker{fakeWorker: stagesWorker(), st: st}
	res, err := buildWith(t, w, 4, stagesDockerfile)
	if err != nil {
		t.Fatalf("a build whose worker cannot fork failed: %v", err)
	}
	if res.ID != serial.ID {
		t.Errorf("the image built is %s, one stage at a time %s", res.ID, serial.ID)
	}
	if st.maxRunning > 1 {
		t.Errorf("%d guests ran at once on one worker", st.maxRunning)
	}
}

// TestCacheMountWaits runs two builds that mount one cache at once: the
// second waits for the first's step, and says so.
func TestCacheMountWaits(t *testing.T) {
	cache := newMemCache()
	release, _, _ := cache.TryLockVolume(CacheVolume("/c"))
	df := []byte("FROM alpine:3.20\nRUN --mount=type=cache,target=/c true\n")
	ctx, cancel := context.WithCancel(context.Background())
	said := make(chan string, 1)
	out := writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "waiting") {
			said <- string(p)
		}
		return len(p), nil
	})
	w := newFakeWorker()
	ended := make(chan error, 1)
	build := func(ctx context.Context) {
		_, err := Build(ctx, w, cache, Options{Dockerfile: df, Progress: NewProgress(out, nil)})
		ended <- err
	}
	go build(ctx)
	if got := <-said; !strings.Contains(got, "waiting for cache mount /c, in use by another step") {
		t.Errorf("the wait: %q", got)
	}
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Errorf("a build cancelled as it waits: %v", err)
	}
	go build(context.Background())
	<-said
	if w.count() != 0 {
		t.Error("the step ran without its cache")
	}
	release()
	if err := <-ended; err != nil || w.count() != 1 {
		t.Errorf("once the cache is free: %v, %d steps", err, w.count())
	}
}

// TestCacheMountPrivate has a step whose private cache another has take a
// volume beside it, which a later one takes again while the first is held.
func TestCacheMountPrivate(t *testing.T) {
	cache, w := newMemCache(), newFakeWorker()
	vol := CacheVolume("/c")
	ids := func(dockerfile string) (out []string) {
		t.Helper()
		if _, err := Build(context.Background(), w, cache, Options{Dockerfile: []byte(dockerfile), NoCache: true}); err != nil {
			t.Fatal(err)
		}
		for _, m := range w.steps[len(w.steps)-1].Run.Mounts {
			out = append(out, strings.TrimPrefix(m.ID, vol))
		}
		return out
	}
	one := "FROM alpine:3.20\nRUN --mount=type=cache,target=/c,sharing=private true\n"
	if got := ids(one); !slices.Equal(got, []string{""}) {
		t.Errorf("a free cache: %q", got)
	}
	release, _, _ := cache.TryLockVolume(vol)
	for range 2 {
		if got := ids(one); !slices.Equal(got, []string{"-p1"}) {
			t.Errorf("a held cache: %q", got)
		}
	}
	release()
	// Private beside one that waits, whatever their order.
	if got := ids("FROM alpine:3.20\nRUN --mount=type=cache,id=/c,target=/a,sharing=private --mount=type=cache,target=/c true\n"); !slices.Equal(got, []string{"-p1", ""}) {
		t.Errorf("a private and a shared mount of one cache: %q", got)
	}
	if len(cache.volumes) != 0 {
		t.Errorf("volumes still held: %v", cache.volumes)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
