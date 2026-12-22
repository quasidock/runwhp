package build

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/quasidock/runwhp/internal/buildcache"
)

// fakeSource is a CacheSource in memory, which puts layers into w.
type fakeSource struct {
	w       *fakeWorker
	entries map[string]buildcache.Entry
	layers  map[string]bool
	broken  bool // Fetch fails

	mu      sync.Mutex
	fetched []string
}

func (s *fakeSource) Lookup(key string) (buildcache.Entry, bool) {
	e, ok := s.entries[key]
	return e, ok
}

func (s *fakeSource) Has(d string) bool { return s.layers[d] }

func (s *fakeSource) Fetch(_ context.Context, d string) error {
	if s.broken {
		return errors.New("the registry went away")
	}
	s.mu.Lock()
	s.fetched = append(s.fetched, d)
	s.mu.Unlock()
	s.w.mu.Lock()
	s.w.layers[d] = true
	s.w.mu.Unlock()
	return nil
}

// sourceOf is what a build that gave res would export, for w to read: the
// layers of every step if max, else the image's.
func sourceOf(t *testing.T, w *fakeWorker, res *Result, max bool) *fakeSource {
	t.Helper()
	s := &fakeSource{w: w, entries: map[string]buildcache.Entry{}, layers: map[string]bool{}}
	image := layersOf(built(t, res))
	for _, e := range res.Steps {
		s.entries[e.Key] = e
		if max || slices.Contains(image, e.DiffID) {
			s.layers[e.DiffID] = true
		}
	}
	return s
}

// farWorker is a fakeWorker of an empty store, whose registry has alpine
// and a toolchain image.
func farWorker() *fakeWorker {
	w := newFakeWorker()
	tool := w.images["alpine:3.20"]
	tool.RootFS.DiffIDs = []digest.Digest{digest.Digest("sha256:" + strings.Repeat("cd", 32)), digest.Digest("sha256:" + strings.Repeat("ce", 32))}
	w.images["golang:1"] = tool
	w.layers = map[string]bool{}
	return w
}

const lazyFile = `FROM golang:1 AS build
WORKDIR /src
RUN fetch deps
RUN make app
FROM alpine:3.20
RUN apk add ca
COPY --from=build /out /app
RUN strip /app
`

// lazyBuild builds dockerfile on w with a cache of its own and src, a
// minute after noon.
func lazyBuild(t *testing.T, w *fakeWorker, cache *memCache, dockerfile string, src ...CacheSource) (*Result, string) {
	t.Helper()
	var out strings.Builder
	now := func() time.Time { return time.Date(2026, 12, 22, 12, 1, 0, 0, time.UTC) }
	res, err := Build(context.Background(), w, cache, Options{Dockerfile: []byte(dockerfile), Now: now, CacheFrom: src,
		Progress: NewProgress(&lockedBuilder{b: &out}, now)})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return res, out.String()
}

// firstBuild builds lazyFile at noon, with nothing cached.
func firstBuild(t *testing.T) *Result {
	t.Helper()
	w := farWorker()
	w.source = newFakeRoot()
	w.source.files["/out"] = &fakeFile{data: "app", mode: 0o755}
	res, err := Build(context.Background(), w, newMemCache(), Options{Dockerfile: []byte(lazyFile),
		Now: func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if w.count() != 5 || len(res.Steps) != 5 || len(w.needed) != 0 {
		t.Fatalf("%d steps ran, %d results, needed %v", w.count(), len(res.Steps), w.needed)
	}
	return res
}

// TestCacheFrom builds with a cache that has it all, on an empty store: no
// step runs, the image is the same, and only its own layers are fetched,
// not the first stage's, nor its base image's.
func TestCacheFrom(t *testing.T) {
	first := firstBuild(t)
	for _, max := range []bool{true, false} {
		w, cache := farWorker(), newMemCache()
		src := sourceOf(t, w, first, max)
		res, out := lazyBuild(t, w, cache, lazyFile, src)
		if res.ID != first.ID || w.count() != 0 {
			t.Errorf("max %v: %d steps ran, image %s, want %s\n%s", max, w.count(), res.ID, first.ID, out)
		}
		if len(src.fetched) != 3 || !slices.Equal(w.needed, []string{"alpine:3.20"}) {
			t.Errorf("max %v: fetched %v, and the layers of %v", max, src.fetched, w.needed)
		}
		if len(res.Steps) != len(first.Steps) {
			t.Errorf("max %v: %d results, want %d", max, len(res.Steps), len(first.Steps))
		}
		// Only results whose layers the store has are its own now.
		if len(cache.entries) != 3 {
			t.Errorf("max %v: the store's cache has %d results, want 3", max, len(cache.entries))
		}
		// Built again, nothing is asked of the source.
		src.fetched, w.needed = nil, nil
		if res, _ := lazyBuild(t, w, cache, lazyFile, src); res.ID != first.ID || w.count() != 0 || src.fetched != nil {
			t.Errorf("max %v: again: %d steps ran, fetched %v", max, w.count(), src.fetched)
		}
	}
}

// TestCacheFromChanged changes a step of a build whose cache is a source:
// the steps before it are the source's still. One in the first stage needs
// layers a mode=min cache lacks, for which the build starts over.
func TestCacheFromChanged(t *testing.T) {
	first := firstBuild(t)
	for _, tt := range []struct {
		name, old, new string
		max            bool
		steps          int
		over           bool
		needed         []string
	}{
		{"last, max", "strip /app", "strip -s /app", true, 1, false, []string{"alpine:3.20"}},
		{"last, min", "strip /app", "strip -s /app", false, 1, false, []string{"alpine:3.20"}},
		// make, COPY and strip.
		{"first stage, max", "make app", "make all", true, 3, false, []string{"alpine:3.20", "golang:1"}},
		// And fetch, whose layer the cache lacks.
		{"first stage, min", "make app", "make all", false, 4, true, []string{"alpine:3.20", "golang:1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := farWorker()
			w.source = newFakeRoot()
			w.source.files["/out"] = &fakeFile{data: "app2", mode: 0o755}
			src := sourceOf(t, w, first, tt.max)
			file := strings.Replace(lazyFile, tt.old, tt.new, 1)
			res, out := lazyBuild(t, w, newMemCache(), file, src)
			if w.count() != tt.steps {
				t.Errorf("%d steps ran, want %d\n%s", w.count(), tt.steps, out)
			}
			if got := strings.Contains(out, "starting over"); got != tt.over || strings.Contains(out, "ERROR") {
				t.Errorf("started over: %v, want %v\n%s", got, tt.over, out)
			}
			slices.Sort(w.needed)
			if !slices.Equal(w.needed, tt.needed) {
				t.Errorf("pulled %v, want %v", w.needed, tt.needed)
			}
			for _, d := range layersOf(built(t, res)) {
				if !w.HasLayer(d) {
					t.Errorf("the image's layer %s is not in the store", d)
				}
			}
		})
	}
}

// TestCacheFromBroken has a source whose layers cannot be fetched after
// all, and one that has the results alone: the build warns, and runs the
// steps itself; layers that come out the same keep their time, and the
// image its ID.
func TestCacheFromBroken(t *testing.T) {
	first := firstBuild(t)
	for _, broken := range []bool{true, false} {
		w := farWorker()
		w.source = newFakeRoot()
		w.source.files["/out"] = &fakeFile{data: "app", mode: 0o755}
		src := sourceOf(t, w, first, true)
		src.broken = broken
		if !broken {
			src.layers = nil
		}
		res, out := lazyBuild(t, w, newMemCache(), lazyFile, src)
		if w.count() != 5 || res.ID != first.ID || strings.Contains(out, "WARNING: ") != broken {
			t.Errorf("broken %v: %d steps ran, image %s, want %s\n%s", broken, w.count(), res.ID, first.ID, out)
		}
	}
}

// TestInlineCache puts the steps' results in the image's configuration,
// which is otherwise the same.
func TestInlineCache(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	configs := map[string]map[string]json.RawMessage{}
	for _, how := range []string{"no", "option", "arg"} {
		o := Options{Dockerfile: []byte(lazyFile), Now: now, InlineCache: how == "option"}
		if how == "arg" {
			o.BuildArgs = map[string]string{"BUILDKIT_INLINE_CACHE": "1"}
		}
		w := farWorker()
		w.source = newFakeRoot()
		w.source.files["/out"] = &fakeFile{data: "app", mode: 0o755}
		res, err := Build(context.Background(), w, newMemCache(), o)
		if err != nil {
			t.Fatal(err)
		}
		var c map[string]json.RawMessage
		if err := json.Unmarshal(res.Config, &c); err != nil {
			t.Fatalf("%s: %v\n%s", how, err, res.Config)
		}
		if n := strings.Count(string(c[buildcache.InlineKey]), `"key":`); (how == "no") != (n == 0) || how != "no" && n != 5 {
			t.Errorf("%s: %d results", how, n)
		}
		delete(c, buildcache.InlineKey)
		configs[how] = c
	}
	if !reflect.DeepEqual(configs["no"], configs["option"]) || !reflect.DeepEqual(configs["no"], configs["arg"]) {
		t.Errorf("the configurations differ: %s", configs)
	}
}

// TestCacheFromGroup builds one Dockerfile twice at once, one build with a
// source: the other takes none of its results whose layers are not there,
// and builds what it needs.
func TestCacheFromGroup(t *testing.T) {
	first := firstBuild(t)
	for range 20 {
		st := &forkState{t: t}
		w := &forkingWorker{fakeWorker: farWorker(), st: st}
		w.source = newFakeRoot()
		w.source.files["/out"] = &fakeFile{data: "app", mode: 0o755}
		src := sourceOf(t, w.fakeWorker, first, false)
		cache := newMemCache()
		g := NewGroup(w, 3, nil)
		var wg sync.WaitGroup
		for _, from := range [][]CacheSource{{src}, nil} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := Build(context.Background(), w, cache, Options{Dockerfile: []byte(lazyFile), CacheFrom: from, Group: g})
				if err != nil {
					t.Errorf("with %d sources: %v", len(from), err)
					return
				}
				for _, d := range layersOf(built(t, res)) {
					if !w.HasLayer(d) {
						t.Errorf("with %d sources: the image's layer %s is not in the store", len(from), d)
					}
				}
			}()
		}
		wg.Wait()
		if err := g.Close(); err != nil {
			t.Error(err)
		}
	}
}
