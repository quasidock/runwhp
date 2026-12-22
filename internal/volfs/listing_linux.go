//go:build linux

package volfs

import "github.com/quasidock/runwhp/internal/fuse"

// Listings: what a guest may cache of a directory's content.
//
// The kernel asks before it lists a directory, each time one is opened, so
// nothing need be recalled as names come and go, nor any change wait: the
// session answers the open with whether the listing the kernel has cached
// is still the directory's. It is if nothing was made, removed or renamed
// there, by any guest, since the open before which it was cached. Only a
// guest that keeps a directory open, and starts its listing again with
// rewinddir(3), does not ask: it compares the directory's times, whose
// lease may let it go by ones a second old.

// listing is a listing a guest may have cached.
type listing struct {
	// looked says the guest has looked names up in the directory since. A
	// listing read anew brings the names' attributes too, in one request,
	// where a cached one has the guest ask for each, once their leases
	// have ended: so the next is read anew.
	looked bool
}

// CacheDir implements fuse.DirCacher: s has just opened the directory id.
func (s *Session) CacheDir(c fuse.Context, id uint64) (cache, keep bool) {
	if !s.leasing(c) {
		return false, false
	}
	s.mu.Lock()
	n, ok := s.nodes[id]
	alone := ok && n.listing == 1
	s.mu.Unlock()
	if !alone {
		// Another listing is under way, which may have begun before a
		// change: what it adds to the cache must not pass for this one's.
		return false, false
	}
	l := &s.v.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.t <= 0 {
		return false, false
	}
	if li := l.listings[n.ino][s]; li != nil && !li.looked {
		return true, true
	}
	if l.listings[n.ino] == nil {
		l.listings[n.ino] = map[*Session]*listing{}
	}
	l.listings[n.ino][s] = &listing{}
	return true, false
}

// lookedUp notes that s's guest found a name in the directory dir by
// looking it up.
func (s *Session) lookedUp(dir uint64) {
	l := &s.v.leases
	l.mu.Lock()
	if li := l.listings[dir][s]; li != nil {
		li.looked = true
	}
	l.mu.Unlock()
}

// unlist forgets s's listing of the directory ino. l.mu is held.
func (l *leases) unlist(ino uint64, s *Session) {
	if m := l.listings[ino]; m != nil {
		delete(m, s)
		if len(m) == 0 {
			delete(l.listings, ino)
		}
	}
}
