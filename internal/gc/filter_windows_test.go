package gc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/image"
)

func TestFilterMatch(t *testing.T) {
	until := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	labels := map[string]string{"tier": "a", "x": ""}
	for _, c := range []struct {
		f       Filter
		created time.Time
		want    bool
	}{
		{Filter{}, time.Time{}, true},
		{Filter{Until: until}, until.Add(-time.Second), true},
		{Filter{Until: until}, until, true}, // Docker's: not after
		{Filter{Until: until}, until.Add(time.Second), false},
		{Filter{Until: until}, time.Time{}, false}, // no time: kept
		{Filter{Labels: []string{"tier"}}, until, true},
		{Filter{Labels: []string{"tier=a"}}, until, true},
		{Filter{Labels: []string{"tier=b"}}, until, false},
		{Filter{Labels: []string{"tier", "x="}}, until, true},
		{Filter{Labels: []string{"tier", "nope"}}, until, false},
		{Filter{NotLabels: []string{"tier"}}, until, false},
		{Filter{NotLabels: []string{"tier=b"}}, until, true},
		{Filter{NotLabels: []string{"nope"}, Labels: []string{"tier=a"}}, until, true},
	} {
		if got := c.f.Match(c.created, labels); got != c.want {
			t.Errorf("%+v.Match(%v) = %v, want %v", c.f, c.created, got, c.want)
		}
	}
}

// imageMade records ref, as fixture.image does, made at created with labels.
func (f *fixture) imageMade(ref, id string, created time.Time, labels map[string]string, layers ...string) {
	cfg, _ := json.Marshal(map[string]any{
		"architecture": "amd64", "os": "linux", "created": created.Format(time.RFC3339),
		"config": map[string]any{"Labels": labels},
		"rootfs": map[string]any{"type": "layers", "diff_ids": append([]string{}, layers...)},
	})
	img := &image.Image{Ref: "index.docker.io/library/" + ref, Digest: digestOf("manifest " + ref + id), ConfigDigest: digestOf(id), Config: cfg}
	if err := image.Open(f.root).Put(ref, img); err != nil {
		f.t.Fatal(err)
	}
}

func TestImagePruneFilter(t *testing.T) {
	s := newStore(t)
	f := &fixture{t, s.root}
	old, recent := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	f.imageMade("old:1", "old", old, map[string]string{"tier": "a"}, f.layer("old", 64<<10))
	f.imageMade("new:1", "new", recent, map[string]string{"tier": "b"}, f.layer("new", 64<<10))
	u := load(t, s.root)
	prune := func(all bool, flt Filter) []string {
		var out []string
		for _, r := range u.ImagePrune(all, flt).Records {
			if r.Image == nil {
				out = append(out, "junk")
				continue
			}
			out = append(out, strings.TrimPrefix(r.Ref, "index.docker.io/library/"))
		}
		slices.Sort(out)
		return out
	}
	// The fixture's own images were made at the start of 2026; c1 uses
	// app:1, but not app:latest, a record of its own; inc is incomplete.
	for _, c := range []struct {
		all  bool
		f    Filter
		want []string
	}{
		{true, Filter{}, []string{"app:latest", "inc:1", "junk", "new:1", "old:1", "other:1"}},
		{true, Filter{Until: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}, []string{"old:1"}},
		{true, Filter{Until: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}, []string{"app:latest", "inc:1", "old:1", "other:1"}},
		{true, Filter{Labels: []string{"tier=b"}}, []string{"new:1"}},
		{true, Filter{Labels: []string{"tier"}, NotLabels: []string{"tier=a"}}, []string{"new:1"}},
		{true, Filter{NotLabels: []string{"tier"}}, []string{"app:latest", "inc:1", "other:1"}},
		{false, Filter{Labels: []string{"tier"}}, nil}, // both tagged
	} {
		if got := prune(c.all, c.f); !slices.Equal(got, c.want) {
			t.Errorf("ImagePrune(%v, %+v) = %q, want %q", c.all, c.f, got, c.want)
		}
	}
	// With a filter, only the layers of the images that go: D, which
	// nothing lists, waits for a prune without one, as Docker frees
	// nothing a filter does not pass.
	p := u.ImagePrune(true, Filter{Until: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)})
	if got := diffIDs(p.Layers); !slices.Equal(got, sorted(digestOf("layer old"))) {
		t.Errorf("layers %q", got)
	}
	if p := u.ImagePrune(true, Filter{Labels: []string{"nosuch"}}); len(p.Records) != 0 || len(p.Layers) != 0 {
		t.Errorf("a filter that passes nothing: %+v", p)
	}
	if p := u.AndCache(u.ImagePrune(true, Filter{Labels: []string{"nosuch"}}), true, Filter{Labels: []string{"nosuch"}}); len(p.Layers) != 0 || len(p.Cache) != 0 {
		t.Errorf("system prune's filter that passes nothing: %+v", p)
	}
	if got := diffIDs(u.ImagePrune(false, Filter{}).Layers); !slices.Contains(got, s.d) {
		t.Errorf("an unfiltered prune leaves D: %q", got)
	}
}

func TestCachePruneFilter(t *testing.T) {
	f := &fixture{t, testRoot(t)}
	cache := buildcache.Open(f.root)
	key := func(s string) string { return strings.TrimPrefix(digestOf(s), "sha256:") }
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	// Three entries of 64 KiB each, used on the 1st, 2nd and 3rd; one
	// that changed nothing, made on the 4th and never used since.
	for _, e := range []buildcache.Entry{
		{Key: key("a"), DiffID: f.layer("a", 64<<10), Created: day(1), Used: day(1)},
		{Key: key("b"), DiffID: f.layer("b", 64<<10), Created: day(1), Used: day(2)},
		{Key: key("c"), DiffID: f.layer("c", 64<<10), Created: day(1), Used: day(3)},
		{Key: key("d"), Created: day(4)},
	} {
		if err := cache.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	u := load(t, f.root)
	size := u.Layers[digestOf("layer a")].Size
	prune := func(flt Filter, space CacheSpace) []string {
		var out []string
		for _, e := range u.CachePrune(false, flt, space).Cache {
			for _, n := range []string{"a", "b", "c", "d"} {
				if e.Key == key(n) {
					out = append(out, n)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		name  string
		f     Filter
		space CacheSpace
		want  []string
	}{
		{"all", Filter{}, CacheSpace{}, []string{"a", "b", "c", "d"}},
		{"until the 2nd", Filter{Until: day(2)}, CacheSpace{}, []string{"a", "b"}},
		{"until the 3rd, made used", Filter{Until: day(3).Add(-time.Hour)}, CacheSpace{}, []string{"a", "b"}},
		{"label", Filter{Labels: []string{"x"}}, CacheSpace{}, nil},
		{"label!", Filter{NotLabels: []string{"x"}}, CacheSpace{}, []string{"a", "b", "c", "d"}},
		{"keep-storage one", Filter{}, CacheSpace{Reserved: size}, []string{"a", "b"}},
		{"max-used two", Filter{}, CacheSpace{MaxUsed: 2 * size}, []string{"a"}},
		{"max-used two, reserved three", Filter{}, CacheSpace{MaxUsed: 2 * size, Reserved: 3 * size}, nil},
		{"min-free one more", Filter{}, CacheSpace{MinFree: 100 << 30, Free: 100<<30 - size}, []string{"a"}},
		{"min-free met", Filter{}, CacheSpace{MinFree: 1 << 20, Free: 1 << 30}, nil},
	} {
		if got := prune(c.f, c.space); !slices.Equal(got, c.want) {
			t.Errorf("%s: CachePrune = %q, want %q", c.name, got, c.want)
		}
	}
	if p := u.CachePrune(true, Filter{Until: day(9)}, CacheSpace{}); len(p.CacheVolumes)+len(p.Bases) != 0 {
		t.Errorf("a filtered prune -a takes cache mounts or bases: %+v", p)
	}
}
