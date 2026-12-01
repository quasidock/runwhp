package volfs

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

var breaker = fuse.Context{PID: 7, Break: true}

// leasing returns a volume whose leases last t, and two sessions whose
// breakers have claimed.
func leasing(t *testing.T, d time.Duration) (*Volume, string, *Session, *Session) {
	t.Helper()
	v, dir := volume(t)
	v.SetCache(d, 10*time.Millisecond)
	a, b := session(t, v), session(t, v)
	a.BreakerClaimed()
	b.BreakerClaimed()
	return v, dir, a, b
}

// recv waits for a batch of breaks to s's guest.
func recv(t *testing.T, s *Session) BreakBatch {
	t.Helper()
	select {
	case msg := <-s.Breaks():
		var b BreakBatch
		if err := json.Unmarshal(msg, &b); err != nil {
			t.Fatal(err)
		}
		return b
	case <-time.After(5 * time.Second):
		t.Fatal("no breaks sent")
	}
	return BreakBatch{}
}

func ack(s *Session, id uint64) {
	b, _ := json.Marshal(BreakAck{ID: id})
	s.Acked(b)
}

// noBreaks checks s's guest is sent nothing.
func noBreaks(t *testing.T, s *Session) {
	t.Helper()
	select {
	case msg := <-s.Breaks():
		t.Fatalf("breaks sent: %s", msg)
	default:
	}
}

func TestLeasesOnlyOnceClaimed(t *testing.T) {
	v, dir := volume(t)
	v.SetCache(time.Second, 0)
	s := session(t, v)
	os.WriteFile(dir+"/f", nil, 0o644)
	e, err := s.Lookup(root, fuse.RootID, "f")
	if err != nil || e.Lease != 0 || e.Attr.Lease != 0 {
		t.Fatalf("before a breaker claims: %+v %v", e, err)
	}
	if s.KeepCache(root, e.Node) {
		t.Error("pages kept before a breaker claims")
	}
	s.BreakerClaimed()
	e, err = s.Lookup(root, fuse.RootID, "f")
	if err != nil || e.Lease != time.Second || e.Attr.Lease != time.Second {
		t.Fatalf("once a breaker claims: %+v %v", e, err)
	}
	if a, _ := s.Getattr(root, e.Node); a.Lease != time.Second {
		t.Errorf("getattr: %+v", a)
	}
	if !s.KeepCache(root, e.Node) {
		t.Error("pages not kept once a breaker claims")
	}
	// The breaker is given nothing to keep.
	if e, _ := s.Lookup(breaker, fuse.RootID, "f"); e.Lease != 0 || e.Attr.Lease != 0 {
		t.Errorf("breaker's lookup: %+v", e)
	}
}

// A name removed is recalled from the guest holding it before the removal
// returns; its breaker's GETATTR of the file it knew is ESTALE until it
// looks the name up again.
func TestLeaseRecallName(t *testing.T) {
	_, dir, a, b := leasing(t, time.Minute)
	os.WriteFile(dir+"/j", []byte("old"), 0o644)
	held, err := a.Lookup(root, fuse.RootID, "j")
	if err != nil || held.Lease == 0 {
		t.Fatalf("lookup: %+v %v", held, err)
	}
	done := make(chan error)
	go func() { done <- b.Unlink(root, fuse.RootID, "j") }()
	batch := recv(t, a)
	if len(batch.Breaks) != 1 || batch.Breaks[0] != (Break{Kind: BreakName, Path: "j"}) {
		t.Fatalf("breaks: %+v", batch)
	}
	select {
	case err := <-done:
		t.Fatalf("unlink returned before its recall was made: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := a.Getattr(breaker, held.Node); err != fuse.ESTALE {
		t.Errorf("breaker's getattr of the removed file: %v, want ESTALE", err)
	}
	if _, err := a.Getattr(root, held.Node); err != nil {
		t.Errorf("anyone else's getattr of it: %v", err)
	}
	if _, err := a.Lookup(breaker, fuse.RootID, "j"); err == nil {
		t.Error("the breaker found the removed name")
	}
	if _, err := a.Getattr(breaker, held.Node); err == fuse.ESTALE {
		t.Error("ESTALE after the breaker looked the name up again")
	}
	ack(a, batch.ID)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Contended now: a name made again there is not leased.
	os.WriteFile(dir+"/j", []byte("new"), 0o644)
	if e, _ := a.Lookup(root, fuse.RootID, "j"); e.Lease != 0 {
		t.Errorf("a contended name leased: %+v", e)
	}
}

// A file's content changed is recalled with a nudged mtime, which makes the
// kernel drop its pages, uncached.
func TestLeaseRecallContent(t *testing.T) {
	_, dir, a, b := leasing(t, time.Minute)
	os.WriteFile(dir+"/f", []byte("aaaa"), 0o644)
	ea, _ := a.Lookup(root, fuse.RootID, "f")
	if ea.Attr.Lease == 0 {
		t.Fatalf("not leased: %+v", ea)
	}
	eb, _ := b.Lookup(root, fuse.RootID, "f")
	fh, err := b.Open(root, eb.Node, uint32(os.O_WRONLY))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		_, err := b.Write(root, eb.Node, fh, 0, []byte("bbbb"))
		done <- err
	}()
	batch := recv(t, a)
	if len(batch.Breaks) != 1 || batch.Breaks[0] != (Break{Kind: BreakAttr, Path: "f"}) {
		t.Fatalf("breaks: %+v", batch)
	}
	real, _ := a.Getattr(root, ea.Node)
	got, err := a.Getattr(breaker, ea.Node)
	if err != nil || !got.Uncached || got.Mtime.Equal(real.Mtime) {
		t.Errorf("breaker's getattr: %+v %v; the file's mtime %v", got, err, real.Mtime)
	}
	ack(a, batch.ID)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Once recalled, the breaker sees the file as it is, uncached.
	if got, _ := a.Getattr(breaker, ea.Node); !got.Mtime.Equal(real.Mtime) || !got.Uncached {
		t.Errorf("breaker's getattr after the ack: %+v", got)
	}
	// Contended: another write recalls nothing, and nothing is leased.
	go func() {
		_, err := b.Write(root, eb.Node, fh, 0, []byte("cccc"))
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	noBreaks(t, a)
	if got, _ := a.Getattr(root, ea.Node); got.Lease != 0 {
		t.Errorf("a contended file leased: %+v", got)
	}
}

// A guest that opened a file is recalled its pages when it changes, though
// it holds no lease on its attributes, which may have run out.
func TestLeaseRecallPages(t *testing.T) {
	_, dir, a, b := leasing(t, time.Minute)
	os.WriteFile(dir+"/f", []byte("aaaa"), 0o644)
	ea, _ := a.Lookup(breaker, fuse.RootID, "f") // no lease
	if !a.KeepCache(root, ea.Node) {
		t.Fatal("pages not kept")
	}
	eb, _ := b.Lookup(root, fuse.RootID, "f")
	fh, _ := b.Open(root, eb.Node, uint32(os.O_WRONLY))
	done := make(chan error)
	go func() {
		_, err := b.Write(root, eb.Node, fh, 0, []byte("bbbb"))
		done <- err
	}()
	batch := recv(t, a)
	if len(batch.Breaks) != 1 || batch.Breaks[0].Kind != BreakAttr {
		t.Fatalf("breaks: %+v", batch)
	}
	ack(a, batch.ID)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A recall the guest never answers holds the change up no longer than the
// lease; three such in a while leave the guest granted nothing.
func TestLeaseRecallOutlasted(t *testing.T) {
	const lease = 300 * time.Millisecond
	v, dir, a, b := leasing(t, lease)
	for i := range 3 {
		os.WriteFile(dir+"/f", nil, 0o644)
		e, _ := a.Lookup(root, fuse.RootID, "f")
		if e.Lease == 0 {
			t.Fatalf("round %d: not leased", i)
		}
		start := time.Now()
		done := make(chan error)
		go func() { done <- b.Unlink(root, fuse.RootID, "f") }()
		recv(t, a)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < lease || d > lease+time.Second {
			t.Errorf("round %d: the removal waited %v for a recall never made", i, d)
		}
		time.Sleep(2*lease + 10*time.Millisecond) // no longer contended
	}
	os.WriteFile(dir+"/g", nil, 0o644)
	if e, _ := a.Lookup(root, fuse.RootID, "g"); e.Lease != 0 {
		t.Errorf("a guest whose recalls ran out three times leased: %+v", e)
	}
	if got := v.breaksExpired.Load(); got != 3 {
		t.Errorf("%d recalls outlasted, want 3", got)
	}
}

// Containers working in different directories recall nothing of each
// other's.
func TestLeaseDisjoint(t *testing.T) {
	_, _, a, b := leasing(t, time.Minute)
	da, _ := a.Mkdir(root, fuse.RootID, "a", 0o755)
	db, _ := b.Mkdir(root, fuse.RootID, "b", 0o755)
	for i := range 20 {
		name := string(rune('m' + i))
		ea, fa := create(t, a, root, da.Node, name, 0o644)
		eb, fb := create(t, b, root, db.Node, name, 0o644)
		a.Write(root, ea.Node, fa, 0, []byte("x"))
		b.Write(root, eb.Node, fb, 0, []byte("y"))
		a.Getattr(root, ea.Node)
		b.Getattr(root, eb.Node)
		a.Release(ea.Node, fa)
		b.Release(eb.Node, fb)
		if err := a.Unlink(root, da.Node, name); err != nil {
			t.Fatal(err)
		}
		if err := b.Unlink(root, db.Node, name); err != nil {
			t.Fatal(err)
		}
	}
	noBreaks(t, a)
	noBreaks(t, b)
}

// A grant that began before a change it raced is uncached.
func TestLeaseGrantRace(t *testing.T) {
	_, dir, a, b := leasing(t, time.Minute)
	os.WriteFile(dir+"/f", nil, 0o644)
	ea, _ := a.Lookup(breaker, fuse.RootID, "f") // known, not leased
	eb, _ := b.Lookup(root, fuse.RootID, "f")
	fh, _ := b.Open(root, eb.Node, uint32(os.O_WRONLY))
	g := a.begin()
	b.Write(root, eb.Node, fh, 0, []byte("x")) // after a's read began
	attr, err := a.getattr(ea.Node)
	if err != nil {
		t.Fatal(err)
	}
	a.grantAttr(root, g, attr.Ino, &attr)
	if attr.Lease != 0 {
		t.Errorf("a grant raced by a change leased: %+v", attr)
	}
}

// What a guest forgot it is not recalled.
func TestLeaseForgotten(t *testing.T) {
	_, dir, a, b := leasing(t, time.Minute)
	os.WriteFile(dir+"/f", nil, 0o644)
	ea, _ := a.Lookup(root, fuse.RootID, "f")
	a.Forget(ea.Node, 1)
	if err := b.Unlink(root, fuse.RootID, "f"); err != nil {
		t.Fatal(err)
	}
	noBreaks(t, a)
}

// A directory's names coming and going do not recall its attributes, but
// a chmod of it does.
func TestLeaseDirectory(t *testing.T) {
	_, _, a, b := leasing(t, time.Minute)
	d, _ := a.Mkdir(root, fuse.RootID, "d", 0o755)
	if ad, _ := a.Getattr(root, d.Node); ad.Lease == 0 {
		t.Fatal("directory not leased")
	}
	db, _ := b.Lookup(root, fuse.RootID, "d")
	e, fh := create(t, b, root, db.Node, "x", 0o644)
	b.Release(e.Node, fh)
	if err := b.Unlink(root, db.Node, "x"); err != nil {
		t.Fatal(err)
	}
	noBreaks(t, a)
	done := make(chan error)
	go func() {
		_, err := b.Setattr(root, db.Node, fuse.SetattrIn{Valid: fuse.SetMode, Mode: 0o700})
		done <- err
	}()
	batch := recv(t, a)
	if len(batch.Breaks) != 1 || batch.Breaks[0] != (Break{Kind: BreakAttr, Path: "d"}) {
		t.Fatalf("breaks: %+v", batch)
	}
	ack(a, batch.ID)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
