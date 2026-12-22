package volfs

import (
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

// TestListingsCached follows what each open of a directory lets its
// guest's kernel do with the listing it cached.
func TestListingsCached(t *testing.T) {
	_, _, a, b := leasing(t, time.Minute)
	d, err := a.Mkdir(root, fuse.RootID, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Lookup(root, fuse.RootID, "d"); err != nil {
		t.Fatal(err)
	}
	mk := func(s *Session, dir uint64, name string) {
		t.Helper()
		// Another guest's leases on names would have it wait: it has none
		// on those made here.
		_, fh := create(t, s, root, dir, name, 0o644)
		s.Release(0, fh)
	}
	mk(a, d.Node, "f")
	type want struct{ cache, keep bool }
	fresh, kept, none := want{true, false}, want{true, true}, want{false, false}
	list := func(what string, s *Session, w want) uint64 {
		t.Helper()
		fh, err := s.Opendir(root, d.Node)
		if err != nil {
			t.Fatal(err)
		}
		cache, keep := s.CacheDir(root, d.Node)
		if (want{cache, keep}) != w {
			t.Errorf("%s: cache %v, keep %v; want %+v", what, cache, keep, w)
		}
		return fh
	}
	once := func(what string, s *Session, w want) {
		t.Helper()
		s.Releasedir(d.Node, list(what, s, w))
	}
	once("the first listing", a, fresh)
	once("an unchanged directory", a, kept)
	once("another guest's first", b, fresh)
	once("another guest's second", b, kept)

	mk(a, d.Node, "g")
	once("after a's own change", a, fresh)
	once("after another's change", b, fresh)
	once("again", b, kept)

	if err := a.Rename(root, d.Node, "g", fuse.RootID, "g", 0); err != nil {
		t.Fatal(err)
	}
	once("after a name moved out", b, fresh)
	if err := a.Rename(root, fuse.RootID, "g", d.Node, "g", 0); err != nil {
		t.Fatal(err)
	}
	once("after a name moved in", b, fresh)
	if err := a.Unlink(root, d.Node, "g"); err != nil {
		t.Fatal(err)
	}
	once("after a name went", b, fresh)
	if _, err := a.Link(root, mustLookup(t, a, d.Node, "f"), d.Node, "h"); err != nil {
		t.Fatal(err)
	}
	once("after a link", b, fresh)
	once("again", b, kept)

	// Overlapping opens.
	first := list("one open", b, kept)
	second := list("a second beside it", b, none)
	mk(a, d.Node, "i")
	b.Releasedir(d.Node, second)
	third := list("a third, the directory changed", b, none)
	b.Releasedir(d.Node, first)
	b.Releasedir(d.Node, third)
	once("alone again", b, fresh)
	once("again", b, kept)

	// A name looked up: the next listing brings the attributes too.
	mustLookup(t, b, d.Node, "f")
	once("after a lookup", b, fresh)
	once("again", b, kept)
	if _, err := b.Lookup(breaker, d.Node, "f"); err != nil {
		t.Fatal(err)
	}
	once("after a breaker's lookup", b, kept)

	// Another directory's change is nothing to this one.
	mk(a, fuse.RootID, "elsewhere")
	once("after a change elsewhere", b, kept)

	b.Forget(d.Node, 1<<30)
	l := &a.v.leases
	l.mu.Lock()
	if l.listings[d.Attr.Ino][b] != nil {
		t.Error("a listing of a directory forgotten is kept")
	}
	l.mu.Unlock()
	a.Close()
	b.Close()
	if n := len(l.listings); n != 0 {
		t.Errorf("%d directories' listings are left with no session", n)
	}
}

func mustLookup(t *testing.T, s *Session, dir uint64, name string) uint64 {
	t.Helper()
	e, err := s.Lookup(root, dir, name)
	if err != nil {
		t.Fatal(err)
	}
	return e.Node
}

// TestListingsNotCached: a guest that holds no leases, as a holder's
// clients, caches no listing.
func TestListingsNotCached(t *testing.T) {
	v, _ := volume(t)
	v.SetCache(0, 0)
	s := session(t, v)
	s.BreakerClaimed()
	for range 2 {
		fh, err := s.Opendir(root, fuse.RootID)
		if err != nil {
			t.Fatal(err)
		}
		if cache, keep := s.CacheDir(root, fuse.RootID); cache || keep {
			t.Errorf("without leases: cache %v, keep %v", cache, keep)
		}
		s.Releasedir(fuse.RootID, fh)
	}
}
