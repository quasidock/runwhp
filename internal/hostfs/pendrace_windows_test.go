//go:build windows

package hostfs

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

// newPending creates name in parent as a guest does, its owner and mode
// left pending, and returns it with its handle.
func newPending(t *testing.T, fs *FS, parent uint64, name string) (fuse.Entry, uint64) {
	t.Helper()
	e, fh, err := fs.Create(ctx, parent, name, fuse.OWronly|fuse.OCreat|fuse.OExcl, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fs.pendMu.Lock()
	_, ok := fs.pend[keyOf(t, fs, e.Node)]
	fs.pendMu.Unlock()
	if !ok {
		t.Skip("the volume keeps no WSL metadata, so nothing is left pending")
	}
	return e, fh
}

func keyOf(t *testing.T, fs *FS, id uint64) fileID {
	t.Helper()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n := fs.nodes[id]
	if n == nil {
		t.Fatalf("no node %d", id)
	}
	return n.key
}

// endsWithin runs f on a goroutine of its own and reports whether it ended
// within d; the caller waits on done for it to end in any case.
func endsWithin(d time.Duration, f func()) (ended bool, done <-chan struct{}) {
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		f()
	}()
	select {
	case <-ch:
		return true, ch
	case <-time.After(d):
		return false, ch
	}
}

// TestPendingGetattrRace has a new file's pending written between a
// GETATTR's stat by name and the overlay after it, which saw neither and
// gave the file Windows's mode, 0755, in iteration 38's e2e matrix.
func TestPendingGetattrRace(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	e, fh := newPending(t, fs, share.Node, "f")
	key := keyOf(t, fs, e.Node)
	closeDelay = 300 * time.Millisecond // the closer writes nothing meanwhile
	t.Cleanup(func() { closeDelay = 0 })
	fs.Release(e.Node, fh) // no longer fresh: GETATTR goes by name

	var done <-chan struct{}
	afterStat = func(k fileID) {
		if k == key && done == nil {
			_, done = endsWithin(100*time.Millisecond, func() { fs.settle(key) })
		}
	}
	t.Cleanup(func() { afterStat = nil })
	a, err := fs.Getattr(ctx, e.Node)
	afterStat = nil
	if err != nil {
		t.Fatal(err)
	}
	if done != nil {
		<-done
	}
	if a.Mode&0o7777 != 0o644 || a.UID != ctx.UID {
		t.Errorf("getattr as the pending is written: mode %o owner %d, want 644 and %d", a.Mode&0o7777, a.UID, ctx.UID)
	}
	fs.drainCloses()
	if st := hostStat(t, filepath.Join(dir, "f")); st.mode&0o7777 != 0o644 {
		t.Errorf("on the host: mode %o", st.mode&0o7777)
	}
}

// TestPendingReaddirPlus sends a READDIRPLUS entry of a file whose pending
// was written after the listing was taken, without its metadata, as the
// listing had none.
func TestPendingReaddirPlus(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	e, fh := newPending(t, fs, share.Node, "f")
	dh, err := fs.Opendir(ctx, share.Node)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Releasedir(share.Node, dh)
	// The first call takes the listing; the reply has room for . and ..
	// only.
	if err := fs.Readdir(ctx, share.Node, dh, 0, true, func(de fuse.DirEntry) bool { return de.Off <= 2 }); err != nil {
		t.Fatal(err)
	}
	fs.Release(e.Node, fh)
	fs.drainCloses()
	var got *fuse.Attr
	if err := fs.Readdir(ctx, share.Node, dh, 2, true, func(de fuse.DirEntry) bool {
		if de.Name == "f" {
			a := de.Entry.Attr
			got = &a
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("no entry f")
	}
	if got.Mode&0o7777 != 0o644 || got.UID != ctx.UID {
		t.Errorf("readdirplus: mode %o owner %d, want 644 and %d", got.Mode&0o7777, got.UID, ctx.UID)
	}
}

// TestPendingChangedAsWritten changes a new file's mode as its pending is
// being written, by an fsync, which wrote the old mode and dropped the new
// one.
func TestPendingChangedAsWritten(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	e, fh := newPending(t, fs, share.Node, "f")
	key := keyOf(t, fs, e.Node)
	var done <-chan struct{}
	applyWritten = func(k fileID) {
		if k == key && done == nil {
			_, done = endsWithin(100*time.Millisecond, func() {
				if _, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetMode, Mode: 0o600}); err != nil {
					t.Error(err)
				}
			})
		}
	}
	t.Cleanup(func() { applyWritten = nil })
	if err := fs.Fsync(ctx, e.Node, fh, false); err != nil {
		t.Fatal(err)
	}
	applyWritten = nil
	if done == nil {
		t.Fatal("fsync wrote nothing")
	}
	<-done
	fs.Release(e.Node, fh)
	fs.drainCloses()
	if st := hostStat(t, filepath.Join(dir, "f")); st.mode&0o7777 != 0o600 {
		t.Errorf("on the host: mode %o, want 600", st.mode&0o7777)
	}
	if a, err := fs.Getattr(ctx, e.Node); err != nil || a.Mode&0o7777 != 0o600 {
		t.Errorf("getattr: mode %o, %v", a.Mode&0o7777, err)
	}
}

// TestPendingClosedHandle writes a pending whose handle a closer has closed
// already, as when a SETATTR found the file open just before its release:
// it was dropped.
func TestPendingClosedHandle(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	e, fh := newPending(t, fs, share.Node, "f")
	key := keyOf(t, fs, e.Node)
	fs.mu.Lock()
	h := fs.handles[fh]
	fs.mu.Unlock()
	fs.Release(e.Node, fh)
	fs.drainCloses()
	if !h.closed {
		t.Fatal("the handle is still open")
	}
	st := hostStat(t, filepath.Join(dir, "f"))
	p := &pending{pendingState: pendingState{h: h, valid: fuse.SetMode, mode: fuse.ModeFile | 0o600, attrs: st.attrs}}
	fs.pendMu.Lock()
	fs.pend[key] = p
	fs.npend.Add(1)
	fs.pendMu.Unlock()
	fs.apply(key, p)
	if st := hostStat(t, filepath.Join(dir, "f")); st.mode&0o7777 != 0o600 {
		t.Errorf("on the host: mode %o, want 600", st.mode&0o7777)
	}
	if fs.npend.Load() != 0 {
		t.Errorf("%d pending left", fs.npend.Load())
	}
}

// TestRenameReleasesLate moves a directory while the RELEASEs of files
// just written in it are still on their way, as the guest sends them in
// the background: Windows refused the move, "Access is denied", in
// iteration 38's e2e matrix.
func TestRenameReleasesLate(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	d, err := fs.Mkdir(ctx, share.Node, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	type open struct{ node, fh uint64 }
	var opens []open
	for i := 0; i < 20; i++ {
		e, fh := tarFile(t, fs, d.Node, fmt.Sprintf("f%d", i), mtime, 0o640)
		opens = append(opens, open{e.Node, fh})
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		for _, o := range opens {
			fs.Release(o.node, o.fh)
		}
	}()
	if err := fs.Rename(ctx, share.Node, "d", share.Node, "d2", 0); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if st := hostStat(t, filepath.Join(dir, "d2", "f7")); st.mode&0o7777 != 0o640 {
		t.Errorf("moved file: mode %o", st.mode&0o7777)
	}
}

// TestRenameHeldOpen moves a directory with a file in it the guest keeps
// open, which Windows refuses for as long as it is.
func TestRenameHeldOpen(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	dirMoveWait = 100 * time.Millisecond
	t.Cleanup(func() { dirMoveWait = 2 * time.Second })
	d, err := fs.Mkdir(ctx, share.Node, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	e, fh := tarFile(t, fs, d.Node, "f", time.Now(), 0o640)
	defer fs.Release(e.Node, fh)
	start := time.Now()
	err = fs.Rename(ctx, share.Node, "d", share.Node, "d2", 0)
	if !errors.Is(err, fuse.EACCES) {
		t.Fatalf("rename: %v, want EACCES", err)
	}
	if took := time.Since(start); took < dirMoveWait || took > dirMoveWait+time.Second {
		t.Errorf("refused after %v", took)
	}
}
