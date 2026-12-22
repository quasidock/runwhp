package build

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/layer"
)

// A build that reads caches besides its own finds results of steps whose
// layers the store lacks. Most of those layers no step needs: a stage whose
// steps are all cached, and that another copies from in a step cached too,
// need not be there, nor need its base image. So such a build leaves a
// layer where it is until a step's guest, or the image built, is made of
// it.

// CacheSource is a cache a build reads besides its own: --cache-from's.
type CacheSource interface {
	// Lookup finds the result of the step of key.
	Lookup(key string) (buildcache.Entry, bool)
	// Has reports whether the source holds the layer diffID, and Fetch
	// puts it into the store.
	Has(diffID string) bool
	Fetch(ctx context.Context, diffID string) error
}

// fetchJobs is how many layers a build fetches from its sources at once.
const fetchJobs = 3

// lazy reports whether the build leaves layers until a step needs them.
func (b *builder) lazy() bool { return len(b.o.CacheFrom) > 0 && !b.o.NoCache }

// lostLayers are layers a step needs that neither the store nor any source
// has, though a cache has the results of the steps that made them.
type lostLayers struct{ diffIDs []string }

func (e *lostLayers) Error() string {
	return "no cache has the layers the step needs: " + strings.Join(e.diffIDs, ", ")
}

// absent are those of layers the store lacks, each once.
func (b *builder) absent(layers []string) []string {
	var out []string
	for _, d := range layers {
		if d != layer.EmptyDiffID && !slices.Contains(out, d) && !b.w.HasLayer(d) {
			out = append(out, d)
		}
	}
	return out
}

// need puts layers into the store: a base image's by pulling it, a cached
// step's from a source. It gives a lostLayers for those it cannot.
func (b *builder) need(ctx context.Context, layers []string) error {
	if !b.lazy() {
		return nil
	}
	missing := b.absent(layers)
	if len(missing) == 0 {
		return nil
	}
	if err := b.w.Need(ctx, missing); err != nil {
		return err
	}
	if missing = b.absent(missing); len(missing) == 0 {
		return nil
	}
	v := b.progress.start(b.vertexName("fetching layers from the build cache"))
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		lost []string
		sem  = make(chan struct{}, fetchJobs)
	)
	for _, d := range missing {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if !b.fetch(ctx, d, v) {
				mu.Lock()
				lost = append(lost, d)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		v.end(err, false)
		return err
	}
	err := b.keepFetched()
	v.end(err, false)
	if err != nil {
		return err
	}
	if len(lost) > 0 {
		slices.Sort(lost)
		return &lostLayers{lost}
	}
	return nil
}

// keepFetched puts the results sources gave into the store's cache, once
// their layers are there.
func (b *builder) keepFetched() error {
	b.importedMu.Lock()
	defer b.importedMu.Unlock()
	for d, entries := range b.imported {
		if !b.w.HasLayer(d) {
			continue
		}
		for _, e := range entries {
			if err := b.cache.Put(e); err != nil {
				return err
			}
		}
		delete(b.imported, d)
	}
	return nil
}

// fetch puts the layer d into the store from the first source it can be
// fetched from, telling v, and reports whether it is there.
func (b *builder) fetch(ctx context.Context, d string, v *Vertex) bool {
	release, err := b.group.lockLayer(ctx, d)
	if err != nil {
		return false
	}
	defer release()
	if b.w.HasLayer(d) {
		return true // another build of the group's, or stage, fetched it
	}
	for _, src := range b.o.CacheFrom {
		if !src.Has(d) {
			continue
		}
		if err := src.Fetch(ctx, d); err == nil {
			v.Log("%s done", d)
			return true
		} else if ctx.Err() != nil {
			return false
		} else {
			v.Log("WARNING: %s: %v", d, err)
		}
	}
	return false
}

// vertexName is a vertex's name, with the build's among a group's.
func (b *builder) vertexName(vertex string) string {
	if b.o.Name != "" {
		return "[" + b.o.Name + "] " + vertex
	}
	return vertex
}

// cachedStep is the result a cache has for key: the store's own, if the
// store has its layer; else a source's. One whose layer is to be had comes
// before one whose layer is nowhere: that is a result still, as a later
// step's may leave the layer unneeded, unless the build has found it is
// needed. A result passed over is returned with false: a layer made again
// that is the same keeps its time.
func (b *builder) cachedStep(key string) (buildcache.Entry, bool) {
	e, ok := b.cache.Get(key)
	if ok && (e.DiffID == "" || b.w.HasLayer(e.DiffID)) {
		return e, true
	}
	if !b.lazy() {
		return e, false
	}
	var found []buildcache.Entry
	if ok {
		found = append(found, e)
	}
	for _, src := range b.o.CacheFrom {
		if x, ok := src.Lookup(key); ok {
			found = append(found, x)
		}
	}
	for _, x := range found {
		if x.DiffID == "" || b.w.HasLayer(x.DiffID) || slices.ContainsFunc(b.o.CacheFrom, func(s CacheSource) bool { return s.Has(x.DiffID) && !b.banned[x.DiffID] }) {
			return x, true
		}
	}
	for _, x := range found {
		if !b.banned[x.DiffID] {
			return x, true
		}
	}
	if len(found) > 0 {
		e = found[0]
	}
	return e, false
}

// keep puts the step's result e into the store's cache: once its layer is
// there, if a source gave it.
func (b *builder) keep(e buildcache.Entry) error {
	e.Used = b.now().UTC()
	if b.lazy() && e.DiffID != "" && !b.w.HasLayer(e.DiffID) {
		b.importedMu.Lock()
		defer b.importedMu.Unlock()
		if b.imported == nil {
			b.imported = map[string][]buildcache.Entry{}
		}
		b.imported[e.DiffID] = append(b.imported[e.DiffID], e)
		return nil
	}
	return b.cache.Put(e)
}

// usable reports whether the build can take a result another of its group
// found: one whose layer the store lacks is only for builds that can do
// without it, or fetch it.
func (b *builder) usable(e buildcache.Entry) bool {
	return e.DiffID == "" || b.w.HasLayer(e.DiffID) || b.lazy() && !b.banned[e.DiffID]
}

// mountLayers are the layers p's mounts take files from.
func mountLayers(p *Process) []string {
	if p == nil {
		return nil
	}
	var out []string
	for _, m := range p.Mounts {
		out = append(out, m.Layers...)
		if m.Seed != nil {
			out = append(out, m.Seed.Layers...)
		}
	}
	return out
}

// took notes that the build took the result e of a step, for its caller to
// export.
func (b *builder) took(e buildcache.Entry) {
	b.stepsMu.Lock()
	defer b.stepsMu.Unlock()
	if !slices.ContainsFunc(b.steps, func(o buildcache.Entry) bool { return o.Key == e.Key }) {
		b.steps = append(b.steps, e)
	}
}

// startOver bans the layers lost names, and reports an error if they were
// banned already.
func startOver(banned map[string]bool, lost *lostLayers) error {
	again := true
	for _, d := range lost.diffIDs {
		if !banned[d] {
			banned[d], again = true, false
		}
	}
	if again {
		return fmt.Errorf("the build needs layers that went missing: %w", lost)
	}
	return nil
}
