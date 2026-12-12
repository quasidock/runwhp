package build

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestNamedContexts checks --build-context: a directory for COPY --from
// and FROM, an image in place of a stage, and the lookup by familiar name.
func TestNamedContexts(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"o": "other", "skip": "s", "d/x": "x"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644)
	}
	other, err := NewContext(dir, []string{"skip"})
	if err != nil {
		t.Fatal(err)
	}
	newWorker := func() *fakeWorker {
		w := newFakeWorker()
		bb := w.images["alpine:3.20"]
		bb.Config.Cmd = []string{"busybox-sh"}
		w.images["busybox:1.36"] = bb
		return w
	}
	contexts := map[string]NamedContext{"extra": {Dir: other}, "base": {Image: "busybox:1.36"}, "alpine": {Image: "busybox:1.36"}}

	// COPY --from a directory reads it, less its own .dockerignore, and
	// keys the step by what it holds.
	w := newWorker()
	cache := newMemCache()
	df := dockerfile("FROM alpine:3.20\nCOPY --from=extra o /o\n")
	run(t, w, cache, Options{Dockerfile: df, Contexts: contexts})
	if puts := w.roots[0].puts; len(puts) != 1 || !slices.Equal(puts[0].entries, []string{"o 755 0:0"}) {
		t.Errorf("COPY --from=extra: puts %+v", puts)
	}
	n := w.count()
	run(t, w, cache, Options{Dockerfile: df, Contexts: contexts})
	if w.count() != n {
		t.Errorf("COPY --from=extra ran again, unchanged")
	}
	os.WriteFile(filepath.Join(dir, "o"), []byte("changed"), 0o644)
	run(t, w, cache, Options{Dockerfile: df, Contexts: contexts})
	if w.count() != n+1 {
		t.Errorf("COPY --from=extra kept its cache when the file changed")
	}
	_, err = Build(context.Background(), newWorker(), newMemCache(), Options{Dockerfile: dockerfile("FROM alpine:3.20\nCOPY --from=extra skip /x\n"), Contexts: contexts, Now: clock()})
	if err == nil || !strings.Contains(err.Error(), `"/skip": not found`) {
		t.Errorf("COPY of an ignored file: %v", err)
	}

	// FROM a directory: one layer, the exporter's history entry.
	w = newWorker()
	cache = newMemCache()
	df = dockerfile("FROM extra\nRUN true\n")
	res, _ := run(t, w, cache, Options{Dockerfile: df, Contexts: contexts})
	img := built(t, res)
	if len(img.History) != 2 || img.History[0].CreatedBy != "local source for extra" || img.History[0].Comment != exporterComment {
		t.Errorf("FROM extra: history %+v", img.History)
	}
	if len(img.RootFS.DiffIDs) != 2 || len(w.steps) != 1 || len(w.steps[0].Layers) != 1 || w.steps[0].Layers[0] != img.RootFS.DiffIDs[0].String() {
		t.Errorf("FROM extra: diff IDs %v, steps' layers %v", img.RootFS.DiffIDs, w.steps[0].Layers)
	}
	if !slices.Equal(img.Config.Env, []string{"PATH=" + DefaultPath}) || img.Config.WorkingDir != "/" && img.Config.WorkingDir != "" {
		t.Errorf("FROM extra: config %+v", img.Config)
	}
	n = w.count()
	res2, _ := run(t, w, cache, Options{Dockerfile: df, Contexts: contexts})
	if w.count() != n || res2.ID != res.ID {
		t.Errorf("FROM extra again: %d steps, want %d; ID %s, want %s", w.count(), n, res2.ID, res.ID)
	}

	// An image context stands for the stage of its name, whose steps are
	// left out, and for FROM docker.io/library/alpine:latest.
	w = newWorker()
	df = dockerfile(`
FROM alpine:3.20 AS base
RUN echo never
FROM base
RUN echo after
`)
	res, _ = run(t, w, newMemCache(), Options{Dockerfile: df, Contexts: contexts})
	if len(w.steps) != 1 || !strings.Contains(strings.Join(w.steps[0].Run.Args, " "), "after") {
		t.Errorf("stage base overridden: steps %d", len(w.steps))
	}
	if c := built(t, res).Config.Cmd; !slices.Equal(c, []string{"busybox-sh"}) {
		t.Errorf("stage base overridden: cmd %q", c)
	}
	w = newWorker()
	res, _ = run(t, w, newMemCache(), Options{Dockerfile: df, Contexts: contexts, Target: "base"})
	if len(w.steps) != 0 || !slices.Equal(built(t, res).Config.Cmd, []string{"busybox-sh"}) {
		t.Errorf("--target base: %d steps, cmd %q", len(w.steps), built(t, res).Config.Cmd)
	}
	w = newWorker()
	res, _ = run(t, w, newMemCache(), Options{Dockerfile: dockerfile("FROM docker.io/library/alpine:latest\n"), Contexts: contexts})
	if !slices.Equal(built(t, res).Config.Cmd, []string{"busybox-sh"}) {
		t.Errorf("FROM docker.io/library/alpine:latest: cmd %q", built(t, res).Config.Cmd)
	}
	// A name matches as it is written: Base is not base.
	if _, ok := (&builder{o: Options{Contexts: contexts}}).named("Base"); ok {
		t.Errorf("Base matched base")
	}
}
