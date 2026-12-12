package build

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestRunMountFrom mounts from= a stage, an image and a directory's named
// context, a bind taking writes, and a cache a stage fills; the source
// stage is built first, and its changes run the step again.
func TestRunMountFrom(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "f"), []byte("x"), 0o644)
	other, err := NewContext(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	main, err := NewContext(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := newFakeWorker()
	bb := w.images["alpine:3.20"]
	bb.Config.Cmd = []string{"busybox-sh"}
	w.images["busybox:1.36"] = bb
	cache := newMemCache()
	df := func(word string) []byte {
		return dockerfile(`
FROM alpine:3.20 AS tools
RUN echo ` + word + ` > /tool
FROM alpine:3.20
RUN --mount=from=tools,source=/tool,target=/t --mount=type=bind,from=busybox:1.36,target=/bb --mount=from=extra,source=sub,target=/e --mount=type=bind,target=/ctx,rw --mount=type=cache,from=tools,source=/,target=/c true
`)
	}
	o := Options{Dockerfile: df("one"), Context: main, Contexts: map[string]NamedContext{"extra": {Dir: other}}}
	res, _ := run(t, w, cache, o)
	if len(w.steps) != 2 {
		t.Fatalf("%d steps, want the tools stage's and the mounting one", len(w.steps))
	}
	tools := w.steps[0]
	p := w.steps[1].Run
	if len(p.Mounts) != 5 {
		t.Fatalf("mounts %+v", p.Mounts)
	}
	byTarget := map[string]Mount{}
	for _, m := range p.Mounts {
		byTarget[m.Target] = m
	}
	toolLayers := append(slices.Clone(tools.Layers), byTarget["/t"].Layers[len(tools.Layers):]...)
	if m := byTarget["/t"]; m.Kind != "layers" || m.Source != "/tool" || !m.ReadOnly || len(m.Layers) != 2 || !slices.Equal(m.Layers, toolLayers) {
		t.Errorf("from=tools: %+v", m)
	}
	if m := byTarget["/bb"]; m.Kind != "layers" || m.Source != "/" || len(m.Layers) != 1 {
		t.Errorf("from=busybox:1.36: %+v", m)
	}
	if m := byTarget["/e"]; m.Kind != "bind" || m.Source != filepath.Join(dir, "sub") || !m.ReadOnly {
		t.Errorf("from=extra: %+v", m)
	}
	if m := byTarget["/ctx"]; m.Kind != "bind" || m.ReadOnly {
		t.Errorf("a bind taking writes: %+v", m)
	}
	m := byTarget["/c"]
	if m.Kind != "cache" || !strings.HasPrefix(m.ID, "seeded-") || m.VolumeRoot == "" || m.Seed == nil || m.Seed.Kind != "layers" || m.Seed.Source != "/" {
		t.Errorf("a cache from=tools: %+v", m)
	}
	// The seeded caches' store goes with the build.
	if _, err := os.Stat(m.VolumeRoot); !os.IsNotExist(err) {
		t.Errorf("the seeded caches' store is still there: %v", err)
	}

	// Cached, until the tools stage changes.
	n := w.count()
	res2, _ := run(t, w, cache, o)
	if w.count() != n || res2.ID != res.ID {
		t.Errorf("unchanged, the build ran %d steps again", w.count()-n)
	}
	o.Dockerfile = df("two")
	run(t, w, cache, o)
	if w.count() != n+2 {
		t.Errorf("with the tools stage changed: %d steps, want 2", w.count()-n)
	}

	// A read-only bind and one taking writes are keyed apart.
	w = newFakeWorker()
	cache = newMemCache()
	run(t, w, cache, Options{Dockerfile: dockerfile("FROM alpine:3.20\nRUN --mount=type=bind,target=/ctx true\n"), Context: main})
	run(t, w, cache, Options{Dockerfile: dockerfile("FROM alpine:3.20\nRUN --mount=type=bind,target=/ctx,rw true\n"), Context: main})
	if w.count() != 2 {
		t.Errorf("rw shared the read-only bind's cache: %d steps", w.count())
	}
}
