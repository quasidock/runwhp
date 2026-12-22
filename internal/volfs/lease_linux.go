//go:build linux

package volfs

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

// Leases: what a container may cache of a shared volume, and their recall.
//
// A guest whose breakers have claimed their role (fuse.ReplayClaimBreaker)
// is granted leases: it may cache, for T, the names it looks up and the
// attributes it is given, and keep a file's pages across opens. Before a
// change another guest makes returns, the server recalls ("breaks") what
// the change makes wrong in every guest holding it, and waits for each to
// say it is done, but no longer than its lease lasts:
//
//   - a name a guest holds, removed or renamed: its breaker stats the
//     name's path with AT_STATX_FORCE_SYNC, whose GETATTR of the file it
//     knew the session answers ESTALE, so that the kernel looks every
//     element up again, LOOKUP_REVAL, and drops the dentry gone wrong;
//   - attributes a guest holds, of a file changed: its breaker stats the
//     file, and the session answers its GETATTR with the attributes as they
//     are, uncached; for a file's content, with an mtime a nanosecond off,
//     which makes the kernel drop the file's pages, mapped ones included,
//     whatever the change did to its size and mtime.
//
// Neither takes a lock in the guest's kernel that a request waiting at the
// server could hold, but for the parent's, shared, as a name looked up
// again is found: so a recall seldom waits, and never longer than the
// lease. An object recalled is then contended for 2T: nobody is granted it,
// so containers working on the same files at once behave as before leases,
// every look a request, and one recall a while is the most they cost.
//
// A directory's attributes are leased too, as a path's walk checks each
// directory's permissions: they are recalled when its own attributes are
// changed, not as names in it come and go, so its times, size and links
// may be T old in other guests.

// leases is a volume's leases, and what changed them.
type leases struct {
	mu        sync.Mutex
	t, margin time.Duration // grant length; what the server adds for delays
	seq       uint64        // mutations so far
	attrs     map[uint64]*leased
	names     map[nameKey]*leased
	pages     map[uint64]map[*Session]bool
	listings  map[uint64]map[*Session]*listing // see listing_linux.go
	sweptAt   time.Time
}

type nameKey struct {
	dir  uint64
	name string
}

// leased is one object's holders, and when it last changed.
type leased struct {
	holders   map[*Session]holder
	mut       uint64 // seq of its last change
	mutAt     time.Time
	contended time.Time // granted to nobody until then
}

type holder struct {
	until time.Time
	ino   uint64 // a name's file
}

// grant is a grant in the making: where the mutations stood as it began.
type grant struct {
	seq   uint64
	start time.Time
}

// SetCache sets how long containers may cache what they are given, t, 0
// for nothing, and how much longer the server takes a lease to last, for
// the time a reply takes to reach the guest's kernel.
func (v *Volume) SetCache(t, margin time.Duration) {
	v.leases.mu.Lock()
	v.leases.t, v.leases.margin = t, margin
	v.leases.mu.Unlock()
}

func (l *leases) init() {
	l.attrs = map[uint64]*leased{}
	l.names = map[nameKey]*leased{}
	l.pages = map[uint64]map[*Session]bool{}
	l.listings = map[uint64]map[*Session]*listing{}
}

// begin starts a grant, before the system call whose result it grants.
func (s *Session) begin() grant {
	l := &s.v.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	return grant{seq: l.seq, start: time.Now()}
}

// leasing reports whether c may be granted leases.
func (s *Session) leasing(c fuse.Context) bool {
	return !c.Replay && !c.Break && s.breaking.Load() && time.Now().UnixNano() >= s.uncachedUntil.Load()
}

// grantTimeout bounds a grant's system call: one that took longer may have
// outlived what records the changes it raced.
const grantTimeout = 10 * time.Second

// grantAttr leases a's attributes, of the file ino, to s, unless it
// changed since g began, or is contended.
func (s *Session) grantAttr(c fuse.Context, g grant, ino uint64, a *fuse.Attr) {
	if !s.leasing(c) {
		return
	}
	l := &s.v.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := grantIn(l, l.attrs, ino, s, g, 0); d > 0 {
		a.Lease = d
		s.granted.Add(1)
	}
}

// grantEntry leases e, found as name in the directory dir, to s: its name
// and its attributes.
func (s *Session) grantEntry(c fuse.Context, g grant, dir uint64, name string, e *fuse.Entry) {
	if !s.leasing(c) || e.Attr.Uncached {
		return
	}
	l := &s.v.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	k := nameKey{dir, name}
	if d := grantIn(l, l.names, k, s, g, e.Attr.Ino); d > 0 {
		e.Lease = d
		s.granted.Add(1)
		if s.nameIdx == nil {
			s.nameIdx = map[uint64][]nameKey{}
		}
		s.nameIdx[e.Attr.Ino] = append(s.nameIdx[e.Attr.Ino], k)
	}
	if d := grantIn(l, l.attrs, e.Attr.Ino, s, g, 0); d > 0 {
		e.Attr.Lease = d
	}
}

// grantIn registers s as holding key, unless it changed since g began, or
// is contended, and returns how long s may cache it, or 0. l.mu is held.
func grantIn[K comparable](l *leases, m map[K]*leased, key K, s *Session, g grant, ino uint64) time.Duration {
	if l.t <= 0 {
		return 0
	}
	now := time.Now()
	if now.Sub(g.start) > grantTimeout {
		return 0
	}
	o := m[key]
	if o != nil && (o.mut > g.seq || now.Before(o.contended)) {
		return 0
	}
	if o == nil {
		o = &leased{holders: map[*Session]holder{}}
		m[key] = o
	}
	o.holders[s] = holder{until: now.Add(l.t + l.margin), ino: ino}
	l.sweep(now)
	return l.t
}

// KeepCache implements fuse.KeepCacher: a guest that holds leases keeps a
// file's pages across opens, unless it is contended. Every guest that
// opens a file is noted, as it may cache its pages from then on.
func (s *Session) KeepCache(c fuse.Context, id uint64) bool {
	if c.Replay || c.Break || !s.breaking.Load() {
		return false
	}
	n, err := s.node(id)
	if err != nil {
		return false
	}
	l := &s.v.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.t <= 0 {
		return false
	}
	p := l.pages[n.ino]
	if p == nil {
		p = map[*Session]bool{}
		l.pages[n.ino] = p
	}
	p[s] = true
	o := l.attrs[n.ino]
	return s.leasing(c) && (o == nil || !time.Now().Before(o.contended))
}

// sweep drops expired holders, and objects nobody holds that changed long
// enough ago that no grant in the making can have begun before, now and
// then. l.mu is held.
func (l *leases) sweep(now time.Time) {
	if now.Sub(l.sweptAt) < 10*time.Second {
		return
	}
	l.sweptAt = now
	sweepMap(l.attrs, now)
	sweepMap(l.names, now)
}

func sweepMap[K comparable](m map[K]*leased, now time.Time) {
	for k, o := range m {
		for s, h := range o.holders {
			if now.After(h.until) {
				delete(o.holders, s)
			}
		}
		if len(o.holders) == 0 && now.After(o.contended) && now.Sub(o.mutAt) > 2*grantTimeout {
			delete(m, k)
		}
	}
}

// forgot drops what s holds of the file ino, its guest having forgotten it.
func (s *Session) forgot(ino uint64) {
	l := &s.v.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	if o := l.attrs[ino]; o != nil {
		delete(o.holders, s)
	}
	if p := l.pages[ino]; p != nil {
		delete(p, s)
		if len(p) == 0 {
			delete(l.pages, ino)
		}
	}
	l.unlist(ino, s)
	// The names that led to it go with it: a dentry holds its inode.
	for _, k := range s.nameIdx[ino] {
		if o := l.names[k]; o != nil {
			if h, ok := o.holders[s]; ok && h.ino == ino {
				delete(o.holders, s)
			}
		}
	}
	delete(s.nameIdx, ino)
}

// dropLeases drops everything s holds, as it closes.
func (s *Session) dropLeases() {
	l := &s.v.leases
	l.mu.Lock()
	for _, o := range l.attrs {
		delete(o.holders, s)
	}
	for _, o := range l.names {
		delete(o.holders, s)
	}
	for ino, p := range l.pages {
		delete(p, s)
		if len(p) == 0 {
			delete(l.pages, ino)
		}
	}
	for ino := range l.listings {
		l.unlist(ino, s)
	}
	l.mu.Unlock()
	s.brk.mu.Lock()
	for id, b := range s.brk.pending {
		close(b.done)
		delete(s.brk.pending, id)
	}
	s.brk.mu.Unlock()
}

// Breaking.

// BreakKind is what a Break recalls.
type BreakKind string

const (
	BreakName BreakKind = "name" // a name, which may lead elsewhere now
	BreakAttr BreakKind = "attr" // a file's attributes, and maybe pages
)

// Break is one recall a guest's breakers make: stat Path, relative to the
// volume's root, without following its last element.
type Break struct {
	Kind BreakKind `json:"kind"`
	Path string    `json:"path"`
}

// BreakBatch is the breaks a guest is sent at once, NoteBreak's payload.
type BreakBatch struct {
	ID     uint64  `json:"id"`
	Breaks []Break `json:"breaks"`
}

// BreakAck is what the guest sends back, NoteAck's payload, once it has
// made a batch's recalls.
type BreakAck struct {
	ID uint64 `json:"id"`
}

// breaking is a session's breaks in flight.
type breaking struct {
	mu      sync.Mutex
	next    uint64
	pending map[uint64]*sent
	// The breakers' GETATTRs of these files are answered ESTALE, and of
	// those, with a nudged mtime, while a break for them is pending.
	stale map[uint64]int
	nudge map[uint64]int
	// staleBy are the names whose LOOKUP by a breaker ends their file's
	// ESTALE: the kernel looked the name up again.
	staleBy  map[nameKey]uint64
	expiries []time.Time
}

type sent struct {
	done  chan struct{}
	stale []uint64
	names []nameKey
	nudge []uint64
}

// Breaks returns the session's breaks to send its guest, for
// fuse.Server.Breaks.
func (s *Session) Breaks() <-chan []byte { return s.breakOut }

// BreakerClaimed implements fuse.BreakerClaimer.
func (s *Session) BreakerClaimed() { s.breaking.Store(true) }

// Acked implements what fuse.Server.OnNote is given: a BreakAck.
func (s *Session) Acked(note []byte) {
	var a BreakAck
	if json.Unmarshal(note, &a) != nil {
		return
	}
	b := &s.brk
	b.mu.Lock()
	defer b.mu.Unlock()
	if p, ok := b.pending[a.ID]; ok {
		b.settle(p)
		delete(b.pending, a.ID)
		close(p.done)
	}
}

// settle ends what p made the breakers' requests get. b.mu is held.
func (b *breaking) settle(p *sent) {
	for _, ino := range p.stale {
		if b.stale[ino]--; b.stale[ino] <= 0 {
			delete(b.stale, ino)
		}
	}
	for _, k := range p.names {
		delete(b.staleBy, k)
	}
	for _, ino := range p.nudge {
		if b.nudge[ino]--; b.nudge[ino] <= 0 {
			delete(b.nudge, ino)
		}
	}
}

// breakerAttr is how the session answers a breaker's GETATTR of the file
// ino, whose attributes, if not ESTALE, are a.
func (s *Session) breakerAttr(ino uint64, a *fuse.Attr) error {
	b := &s.brk
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stale[ino] > 0 {
		return fuse.ESTALE
	}
	if b.nudge[ino] > 0 {
		a.Mtime = a.Mtime.Add(-time.Nanosecond)
	}
	a.Uncached = true
	return nil
}

// breakerLooked notes a breaker's LOOKUP of name in dir: the kernel has
// looked it up again, so its old file's ESTALE is done.
func (s *Session) breakerLooked(dir uint64, name string) {
	b := &s.brk
	b.mu.Lock()
	defer b.mu.Unlock()
	k := nameKey{dir, name}
	if ino, ok := b.staleBy[k]; ok {
		delete(b.staleBy, k)
		if b.stale[ino]--; b.stale[ino] <= 0 {
			delete(b.stale, ino)
		}
	}
}

// change is what a mutation changed, for the breaks it needs.
type change struct {
	names []nameChanged
	attrs []attrChanged
}

type nameChanged struct {
	dir  *node // the directory
	name string
}

type attrChanged struct {
	n       *node
	content bool // its content, so its pages too
}

// mutated is called once a mutation of s's has been made: it records the
// change, recalls it from every other guest holding what it changed, and
// waits for them, no longer than their leases.
func (s *Session) mutated(ch change) {
	l := &s.v.leases
	now := time.Now()
	type recall struct {
		names []int // indexes into ch.names
		attrs []int // into ch.attrs
		stale map[uint64]nameKey
		until time.Time
	}
	recalls := map[*Session]*recall{}
	get := func(h *Session, until time.Time) *recall {
		r := recalls[h]
		if r == nil {
			r = &recall{stale: map[uint64]nameKey{}}
			recalls[h] = r
		}
		if until.After(r.until) {
			r.until = until
		}
		return r
	}
	l.mu.Lock()
	l.seq++
	for i, n := range ch.names {
		delete(l.listings, n.dir.ino)
		k := nameKey{n.dir.ino, n.name}
		o := l.names[k]
		if o == nil {
			o = &leased{holders: map[*Session]holder{}}
			l.names[k] = o
		}
		o.mut, o.mutAt = l.seq, now
		recalled := false
		for h, hd := range o.holders {
			if h == s || now.After(hd.until) {
				continue
			}
			r := get(h, hd.until)
			r.names = append(r.names, i)
			if hd.ino != 0 {
				r.stale[hd.ino] = k
			}
			recalled = true
		}
		clear(o.holders)
		if recalled {
			o.contended = now.Add(2 * l.t)
		}
	}
	for i, a := range ch.attrs {
		o := l.attrs[a.n.ino]
		if o == nil {
			o = &leased{holders: map[*Session]holder{}}
			l.attrs[a.n.ino] = o
		}
		o.mut, o.mutAt = l.seq, now
		if now.Before(o.contended) {
			continue // nobody holds it: as before leases
		}
		holders := map[*Session]time.Time{}
		for h, hd := range o.holders {
			if h != s && now.Before(hd.until) {
				holders[h] = hd.until
			}
		}
		if a.content {
			// Guests that opened the file may have its pages, leased
			// attributes or not: mapped pages a stat does not drop.
			for h := range l.pages[a.n.ino] {
				if _, ok := holders[h]; !ok && h != s {
					holders[h] = now.Add(l.t + l.margin)
				}
			}
		}
		clear(o.holders)
		if len(holders) == 0 {
			continue
		}
		o.contended = now.Add(2 * l.t)
		for h, until := range holders {
			r := get(h, until)
			r.attrs = append(r.attrs, i)
		}
	}
	l.mu.Unlock()
	if len(recalls) == 0 {
		return
	}
	// Where each object recalled is, worked out only now that some guest
	// holds it: it costs a readlink and a stat a path element.
	namePaths := map[int]string{}
	attrPaths := map[int]string{}
	type waiting struct {
		h     *Session
		done  chan struct{}
		until time.Time
	}
	var waits []waiting
	for h, r := range recalls {
		var breaks []Break
		var nudge []uint64
		for _, i := range r.names {
			p, ok := namePaths[i]
			if !ok {
				if dir := s.pathOfNode(ch.names[i].dir); dir != "" || ch.names[i].dir.id == fuse.RootID {
					p = joinPath(dir, ch.names[i].name)
				}
				namePaths[i] = p
			}
			if p != "" {
				breaks = append(breaks, Break{Kind: BreakName, Path: p})
			}
		}
		for _, i := range r.attrs {
			p, ok := attrPaths[i]
			if !ok {
				p = s.pathOfNode(ch.attrs[i].n)
				attrPaths[i] = p
			}
			// A file removed is reached by no name: what the others cache
			// of it lasts until their leases end.
			if p != "" {
				breaks = append(breaks, Break{Kind: BreakAttr, Path: p})
				if ch.attrs[i].content {
					nudge = append(nudge, ch.attrs[i].n.ino)
				}
			}
		}
		if len(breaks) == 0 {
			continue
		}
		if done := h.sendBreaks(breaks, r.stale, nudge); done != nil {
			waits = append(waits, waiting{h, done, r.until})
		}
	}
	start := time.Now()
	for _, w := range waits {
		t := time.NewTimer(time.Until(w.until))
		select {
		case <-w.done:
			s.v.breaksDone.Add(1)
		case <-t.C:
			s.v.breaksExpired.Add(1)
			w.h.expired()
		case <-s.closed:
		}
		t.Stop()
	}
	if len(waits) > 0 {
		s.v.recallWaits.add(time.Since(start))
	}
}

// waits keeps the last samples of how long changes waited for their
// recalls.
type waits struct {
	mu sync.Mutex
	d  [4096]time.Duration
	n  int
}

func (w *waits) add(d time.Duration) {
	w.mu.Lock()
	w.d[w.n%len(w.d)] = d
	w.n++
	w.mu.Unlock()
}

func (w *waits) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := min(w.n, len(w.d))
	if n == 0 {
		return ""
	}
	s := append([]time.Duration(nil), w.d[:n]...)
	slices.Sort(s)
	return fmt.Sprintf(", changes waited p50 %v p99 %v", s[n/2], s[n*99/100])
}

// sendBreaks sends the session's guest breaks, and returns a channel
// closed once it has made them, or nil if it cannot be asked.
func (s *Session) sendBreaks(breaks []Break, stale map[uint64]nameKey, nudge []uint64) chan struct{} {
	b := &s.brk
	b.mu.Lock()
	b.next++
	id := b.next
	p := &sent{done: make(chan struct{}), nudge: nudge}
	for ino, k := range stale {
		b.stale[ino]++
		p.stale = append(p.stale, ino)
		b.staleBy[k] = ino
		p.names = append(p.names, k)
	}
	for _, ino := range nudge {
		b.nudge[ino]++
	}
	b.pending[id] = p
	b.mu.Unlock()
	msg, _ := json.Marshal(BreakBatch{ID: id, Breaks: breaks})
	s.v.breaksSent.Add(uint64(len(breaks)))
	select {
	case s.breakOut <- msg:
		return p.done
	case <-s.closed:
	case <-time.After(time.Second):
		// The stream does not take it: the session is going.
	}
	b.mu.Lock()
	if _, ok := b.pending[id]; ok {
		b.settle(p)
		delete(b.pending, id)
	}
	b.mu.Unlock()
	return nil
}

// expired notes a break of s's that its lease outlasted. A session whose
// breaks keep expiring, its guest paused or busy past what a recall may
// take, is granted nothing for a while, so as not to hold up the others.
func (s *Session) expired() {
	b := &s.brk
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.expiries = append(b.expiries, now)
	recent := b.expiries[:0]
	for _, t := range b.expiries {
		if now.Sub(t) < 10*time.Second {
			recent = append(recent, t)
		}
	}
	b.expiries = recent
	if len(recent) >= 3 {
		s.uncachedUntil.Store(now.Add(30 * time.Second).UnixNano())
		b.expiries = nil
	}
}

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// pathOfNode is where n is, relative to the volume's root, or "" if it has
// been removed.
func (s *Session) pathOfNode(n *node) string {
	if n.fd < 0 || n.id == fuse.RootID {
		return ""
	}
	rel, _, ok := s.v.pathOf(n.fd)
	if !ok {
		return ""
	}
	return rel
}

// LeaseStats says what the volume's leases have done.
func (v *Volume) LeaseStats() string {
	return fmt.Sprintf("leases: %d recalls sent, %d done, %d outlasted%s", v.breaksSent.Load(), v.breaksDone.Load(), v.breaksExpired.Load(), v.recallWaits.String())
}

// sessionLeases is a session's part in leasing.
type sessionLeases struct {
	breaking      atomic.Bool  // its breakers have claimed
	uncachedUntil atomic.Int64 // UnixNano
	granted       atomic.Uint64
	brk           breaking
	breakOut      chan []byte
	nameIdx       map[uint64][]nameKey // file -> names leased that lead to it; under leases.mu
}

func (sl *sessionLeases) init() {
	sl.brk = breaking{pending: map[uint64]*sent{}, stale: map[uint64]int{}, nudge: map[uint64]int{}, staleBy: map[nameKey]uint64{}}
	sl.breakOut = make(chan []byte)
}

// volumeLeases is the volume's part.
type volumeLeases struct {
	leases                                leases
	breaksSent, breaksDone, breaksExpired atomic.Uint64
	recallWaits                           waits
}
