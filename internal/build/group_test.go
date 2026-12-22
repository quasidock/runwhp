package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// buildGroup builds the Dockerfiles at once in one group of up to workers
// guests, and returns the progress and each build's result.
func buildGroup(t *testing.T, w Worker, cache Cache, workers int, noCache bool, dockerfiles ...string) (string, []*Result, []error) {
	t.Helper()
	var out strings.Builder
	now := func() time.Time { return time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC) }
	g := NewGroup(w, workers, NewProgress(&lockedBuilder{b: &out}, now))
	res, errs := make([]*Result, len(dockerfiles)), make([]error, len(dockerfiles))
	var wg sync.WaitGroup
	for i, df := range dockerfiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i], errs[i] = Build(context.Background(), w, cache, Options{Dockerfile: []byte(df), NoCache: noCache, Now: now, Group: g, Name: fmt.Sprintf("s%d", i)})
		}()
	}
	ended := make(chan struct{})
	go func() { wg.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the builds are stuck")
	}
	if err := g.Close(); err != nil {
		t.Error(err)
	}
	return out.String(), res, errs
}

// TestGroup builds three files at once, two with a stage in common: it is
// built once, with the cache and without, on any number of workers.
func TestGroup(t *testing.T) {
	common := "FROM alpine:3.20 AS base\nRUN make base\n"
	files := []string{common + "FROM base\nRUN make one\n", common + "FROM base\nRUN make two\n", "FROM alpine:3.20\nRUN make three\n"}
	for _, workers := range []int{1, 2, 4} {
		for _, noCache := range []bool{false, true} {
			st := &forkState{t: t, delay: 20 * time.Millisecond}
			w := &forkingWorker{fakeWorker: newFakeWorker(), st: st}
			out, res, errs := buildGroup(t, w, newMemCache(), workers, noCache, files...)
			for i, err := range errs {
				if err != nil {
					t.Fatalf("%d workers, no cache %v: build %d: %v", workers, noCache, i, err)
				}
			}
			if n := w.count(); n != 4 {
				t.Errorf("%d workers, no cache %v: %d steps ran, want 4", workers, noCache, n)
			}
			if st.maxRunning > workers || workers > 1 && st.maxRunning < 2 {
				t.Errorf("%d workers: %d guests at once", workers, st.maxRunning)
			}
			if a, b := layersOf(built(t, res[0])), layersOf(built(t, res[1])); a[1] != b[1] || a[2] == b[2] {
				t.Errorf("the layers of the two: %v, %v", a, b)
			}
			if st.closed != st.forks {
				t.Errorf("%d of %d forked workers closed", st.closed, st.forks)
			}
			for _, want := range []string{"[s0 base 2/2] RUN make base", "[s1 stage-1 1/1] RUN make two", "[s2 2/2] RUN make three"} {
				if !strings.Contains(out, want) {
					t.Errorf("progress lacks %q:\n%s", want, out)
				}
			}
			// One numbering: no number names two steps.
			seen := map[string]string{}
			for l := range strings.SplitSeq(out, "\n") {
				n, name, ok := strings.Cut(l, " [")
				if !ok {
					continue
				}
				if was, ok := seen[n]; ok && was != name {
					t.Errorf("%s is both [%s and [%s", n, was, name)
				}
				seen[n] = name
			}
		}
	}
}

// TestGroupStepFails has two builds with a failing step in common: both
// fail with it, neither waiting on the other for ever.
func TestGroupStepFails(t *testing.T) {
	st := &forkState{t: t, delay: 5 * time.Millisecond}
	w := &forkingWorker{fakeWorker: newFakeWorker(), st: st}
	w.fail = "make bad"
	df := "FROM alpine:3.20\nRUN make bad\n"
	_, _, errs := buildGroup(t, w, newMemCache(), 2, false, df, df)
	for i, err := range errs {
		var ee *ExitError
		if !errors.As(err, &ee) || ee.Code != 3 {
			t.Errorf("build %d: %v", i, err)
		}
	}
}

// TestSeededOutlastsWorkers removes the volumes caches from= seed once the
// workers have ended, whose guests had them open.
func TestSeededOutlastsWorkers(t *testing.T) {
	st := &forkState{t: t, delay: 20 * time.Millisecond}
	w := &forkingWorker{fakeWorker: newFakeWorker(), st: st}
	root := func() string {
		for _, s := range w.steps {
			if s.Run != nil && len(s.Run.Mounts) > 0 {
				return s.Run.Mounts[0].VolumeRoot
			}
		}
		return ""
	}
	st.onClose = func() {
		if _, err := os.Stat(root()); err != nil {
			t.Errorf("a worker closed after its volumes went: %v", err)
		}
	}
	w.source = newFakeRoot()
	w.source.files["/f"] = &fakeFile{data: "x", mode: 0o644}
	file := "FROM alpine:3.20 AS src\nRUN make src\n" +
		"FROM alpine:3.20 AS a\nRUN --mount=type=cache,from=src,target=/c one\nFROM alpine:3.20 AS b\nRUN --mount=type=cache,from=src,target=/c two\n" +
		"FROM alpine:3.20\nCOPY --from=a /f /a\nCOPY --from=b /f /b\n"
	if _, err := Build(context.Background(), w, newMemCache(), Options{Dockerfile: []byte(file), Workers: 3, TempDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if st.closed == 0 || root() == "" {
		t.Fatalf("%d workers closed, volumes in %q", st.closed, root())
	}
	if _, err := os.Stat(root()); !os.IsNotExist(err) {
		t.Errorf("the seeded volumes are left: %v", err)
	}
}

func TestImageRefs(t *testing.T) {
	for _, c := range []struct {
		dockerfile string
		o          Options
		want       []string
	}{
		{dockerfile: "FROM a:1\nRUN true\n", want: []string{"a:1"}},
		{dockerfile: "ARG V=1\nARG B=x\nFROM $B:$V\n", o: Options{BuildArgs: map[string]string{"V": "2"}}, want: []string{"x:2"}},
		{dockerfile: "FROM a AS one\nFROM b AS two\nFROM scratch\nCOPY --from=one / /\n", want: []string{"a"}},
		{dockerfile: "FROM a AS one\nFROM b AS two\nFROM one\n", o: Options{Target: "two"}, want: []string{"b"}},
		{dockerfile: "FROM a\nCOPY --from=c:3 /x /x\nRUN --mount=type=bind,from=d,target=/d --mount=type=cache,target=/c true\nCOPY --from=a /y /y\n", want: []string{"a", "c:3", "d"}},
		{dockerfile: "FROM base\nCOPY --from=files / /\n", o: Options{Contexts: map[string]NamedContext{"base": {Image: "p-base"}, "files": {Dir: &Context{}}}}, want: []string{"p-base"}},
	} {
		c.o.Dockerfile = []byte(c.dockerfile)
		got, err := ImageRefs(c.o)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, %v, want %q", c.dockerfile, got, err, c.want)
		}
	}
	if _, err := ImageRefs(Options{Dockerfile: []byte("FRM a\n")}); err == nil {
		t.Error("a bad Dockerfile")
	}
}
