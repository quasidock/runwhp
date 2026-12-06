//go:build windows

package hostfs

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
)

// hostStat is what Windows itself says of a file, nothing pending laid over.
func hostStat(t *testing.T, p string) fileStat {
	t.Helper()
	st, err := statPath(ntPath(`\\?\` + p))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// tarFile does to a new file what GNU tar does as it extracts one: create,
// write, then times, owner and mode, each a SETATTR of its own.
func tarFile(t *testing.T, fs *FS, parent uint64, name string, mtime time.Time, mode uint32) (fuse.Entry, uint64) {
	t.Helper()
	e, fh, err := fs.Create(ctx, parent, name, fuse.OWronly|fuse.OCreat|fuse.OExcl, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Write(ctx, e.Node, fh, 0, []byte("data\n")); err != nil {
		t.Fatal(err)
	}
	for _, in := range []fuse.SetattrIn{
		{Valid: fuse.SetAtime | fuse.SetMtime, Atime: mtime, Mtime: mtime},
		{Valid: fuse.SetUID | fuse.SetGID | fuse.SetKillSuidgid, UID: 0, GID: 0},
		{Valid: fuse.SetMode, Mode: mode},
	} {
		if _, err := fs.Setattr(ctx, e.Node, in); err != nil {
			t.Fatal(err)
		}
	}
	return e, fh
}

func TestPendingMetadata(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 700, time.UTC)

	e, fh := tarFile(t, fs, share.Node, "f", mtime, 0o4755)
	var err error
	// The guest sees what it set at once, by node and through its handle.
	want := func(what string, a fuse.Attr, err error) {
		t.Helper()
		if err != nil || a.Mode != fuse.ModeFile|0o4755 || a.UID != 0 || a.GID != 0 || !a.Mtime.Equal(mtime) {
			t.Errorf("%s: mode %o, owner %d:%d, mtime %v, %v", what, a.Mode, a.UID, a.GID, a.Mtime, err)
		}
	}
	a, err := fs.Getattr(ctx, e.Node)
	want("getattr", a, err)
	a, err = fs.GetattrHandle(ctx, e.Node, fh)
	want("getattr through the handle", a, err)
	l, err := fs.Lookup(ctx, share.Node, "F")
	want("lookup by another spelling", l.Attr, err)
	// Windows has the file without its WSL metadata until it is closed.
	if st := hostStat(t, filepath.Join(dir, "f")); st.lxFlags != 0 {
		t.Errorf("before release, Windows has metadata %#x: mode %o owner %d", st.lxFlags, st.mode, st.uid)
	}
	fs.Release(e.Node, fh)
	fs.drainCloses() // Windows sees the file closed once a closer closed it
	st := hostStat(t, filepath.Join(dir, "f"))
	if st.mode != fuse.ModeFile|0o4755 || st.uid != 0 || st.gid != 0 || !fromFiletime(st.written).Equal(mtime) {
		t.Errorf("after release, Windows has mode %o owner %d:%d mtime %v", st.mode, st.uid, st.gid, fromFiletime(st.written))
	}
	if st.attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
		t.Error("a writable file is read-only")
	}
	if fs.npend.Load() != 0 || len(fs.pend) != 0 || len(fs.fresh) != 0 || len(fs.opens) != 0 {
		t.Errorf("left behind: %d pending, %d fresh, %d open", len(fs.pend), len(fs.fresh), len(fs.opens))
	}

	// A file made and closed with no change keeps what it was made with.
	e, fh, err = fs.Create(ctx, share.Node, "plain", fuse.OWronly|fuse.OCreat|fuse.OExcl, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	if e.Attr.Mode != fuse.ModeFile|0o640 || e.Attr.UID != 1000 || e.Attr.GID != 1001 {
		t.Errorf("new file: mode %o owner %d:%d", e.Attr.Mode, e.Attr.UID, e.Attr.GID)
	}
	fs.Release(e.Node, fh)
	fs.drainCloses()
	if st := hostStat(t, filepath.Join(dir, "plain")); st.mode != fuse.ModeFile|0o640 || st.uid != 1000 || st.gid != 1001 {
		t.Errorf("plain file: mode %o owner %d:%d", st.mode, st.uid, st.gid)
	}
	// One made only to be read has its metadata at once.
	e, fh, err = fs.Create(ctx, share.Node, "rdonly", fuse.ORdonly|fuse.OCreat|fuse.OExcl, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	if st := hostStat(t, filepath.Join(dir, "rdonly")); st.mode != fuse.ModeFile|0o640 || st.uid != 1000 {
		t.Errorf("read-only open: mode %o owner %d", st.mode, st.uid)
	}
	fs.Release(e.Node, fh)

	// Without the owner's write bit, the file is read-only on Windows too.
	e, fh = tarFile(t, fs, share.Node, "ro", mtime, 0o444)
	fs.Release(e.Node, fh)
	fs.drainCloses()
	if st := hostStat(t, filepath.Join(dir, "ro")); st.attrs&windows.FILE_ATTRIBUTE_READONLY == 0 || st.mode&0o7777 != 0o444 {
		t.Errorf("mode 0444: attributes %#x, mode %o", st.attrs, st.mode)
	}
}

func TestPendingSettles(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)

	// A second open writes what is pending first, and later changes are
	// made at once.
	e, fh := tarFile(t, fs, share.Node, "two", mtime, 0o640)
	fh2, err := fs.Open(ctx, e.Node, fuse.ORdonly)
	if err != nil {
		t.Fatal(err)
	}
	if st := hostStat(t, filepath.Join(dir, "two")); st.mode&0o7777 != 0o640 || st.uid != 0 {
		t.Errorf("after a second open: mode %o owner %d", st.mode, st.uid)
	}
	if _, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetMode, Mode: 0o600}); err != nil {
		t.Fatal(err)
	}
	if st := hostStat(t, filepath.Join(dir, "two")); st.mode&0o7777 != 0o600 {
		t.Errorf("a change with two handles open waited: mode %o", st.mode)
	}
	fs.Release(e.Node, fh)
	fs.Release(e.Node, fh2)
	fs.drainCloses()
	if st := hostStat(t, filepath.Join(dir, "two")); st.mode&0o7777 != 0o600 {
		t.Errorf("the first handle's release undid a later change: mode %o", st.mode)
	}

	// A file opened, not created, is changed at once.
	fh, err = fs.Open(ctx, e.Node, fuse.OWronly)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetMode, Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if st := hostStat(t, filepath.Join(dir, "two")); st.mode&0o7777 != 0o644 {
		t.Errorf("an opened file's change waited: mode %o", st.mode)
	}
	fs.Release(e.Node, fh)

	// A truncate is made at once, with what is pending.
	e, fh = tarFile(t, fs, share.Node, "trunc", mtime, 0o640)
	if _, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetSize, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if st := hostStat(t, filepath.Join(dir, "trunc")); st.size != 1 || st.mode&0o7777 != 0o640 {
		t.Errorf("truncate: size %d, mode %o", st.size, st.mode)
	}
	fs.Release(e.Node, fh)

	// fsync writes it.
	e, fh = tarFile(t, fs, share.Node, "sync", mtime, 0o640)
	if err := fs.Fsync(ctx, e.Node, fh, false); err != nil {
		t.Fatal(err)
	}
	if st := hostStat(t, filepath.Join(dir, "sync")); st.mode&0o7777 != 0o640 {
		t.Errorf("fsync: mode %o", st.mode)
	}
	fs.Release(e.Node, fh)

	// Closing the file system writes it.
	e, _ = tarFile(t, fs, share.Node, "close", mtime, 0o640)
	fs.Close()
	if st := hostStat(t, filepath.Join(dir, "close")); st.mode&0o7777 != 0o640 || st.uid != 0 {
		t.Errorf("close: mode %o owner %d", st.mode, st.uid)
	}
}

func TestKillSuidgid(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	for _, c := range []struct{ mode, want uint32 }{
		{0o4755, 0o755},
		{0o2755, 0o755},
		{0o2745, 0o2745}, // setgid without group execute is a lock flag
		{0o0644, 0o644},
	} {
		// Pending, and made at once on a file opened again.
		e, fh, err := fs.Create(ctx, share.Node, fmt.Sprintf("k%o", c.mode), fuse.ORdwr|fuse.OCreat, c.mode)
		if err != nil {
			t.Fatal(err)
		}
		a, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetUID | fuse.SetKillSuidgid, UID: 5})
		if err != nil || a.Mode&0o7777 != c.want || a.UID != 5 {
			t.Errorf("chown of a new %o file: %o owner %d, %v", c.mode, a.Mode&0o7777, a.UID, err)
		}
		fs.Release(e.Node, fh)
		if _, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetMode, Mode: c.mode}); err != nil {
			t.Fatal(err)
		}
		if err := fs.KillSuidgid(ctx, e.Node, 0); err != nil {
			t.Fatal(err)
		}
		if st := hostStat(t, filepath.Join(dir, fmt.Sprintf("k%o", c.mode))); st.mode&0o7777 != c.want || st.uid != 5 {
			t.Errorf("kill on a %o file: %o owner %d", c.mode, st.mode&0o7777, st.uid)
		}
	}
}

// TestPendingConcurrent extracts files from many goroutines while others
// look at them, for the race detector.
func TestPendingConcurrent(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				name := fmt.Sprintf("g%d-%d", g, i)
				e, fh := tarFile(t, fs, share.Node, name, mtime, 0o640)
				if l, err := fs.Lookup(ctx, share.Node, name); err != nil || l.Attr.Mode&0o7777 != 0o640 {
					t.Errorf("%s: lookup %o, %v", name, l.Attr.Mode, err)
				}
				fs.Release(e.Node, fh)
				// By name now, as a closer may be writing the file.
				if a, err := fs.Getattr(ctx, e.Node); err != nil || a.Mode&0o7777 != 0o640 || a.UID != 0 {
					t.Errorf("%s: getattr after release %o owner %d, %v", name, a.Mode, a.UID, err)
				}
			}
		}()
	}
	wg.Wait()
	fs.drainCloses()
	for g := 0; g < 8; g++ {
		for i := 0; i < 20; i++ {
			if st := hostStat(t, filepath.Join(dir, fmt.Sprintf("g%d-%d", g, i))); st.mode&0o7777 != 0o640 || st.uid != 0 {
				t.Errorf("g%d-%d: mode %o owner %d", g, i, st.mode, st.uid)
			}
		}
	}
}

// TestReleaseThenRename renames and removes a directory as soon as the
// files written in it are released, which Windows refuses while a closer
// still holds one open.
func TestReleaseThenRename(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	closeDelay = 2 * time.Millisecond
	t.Cleanup(func() { closeDelay = 0 })
	for round := 0; round < 5; round++ {
		d, err := fs.Mkdir(ctx, share.Node, "d", 0o755)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 50; i++ {
			e, fh := tarFile(t, fs, d.Node, fmt.Sprintf("f%d", i), mtime, 0o640)
			fs.Release(e.Node, fh)
		}
		if err := fs.Rename(ctx, share.Node, "d", share.Node, "d2", 0); err != nil {
			t.Fatalf("round %d: rename: %v", round, err)
		}
		for i := 0; i < 50; i++ {
			if err := fs.Unlink(ctx, d.Node, fmt.Sprintf("f%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		if err := fs.Rmdir(ctx, share.Node, "d2"); err != nil {
			t.Fatalf("round %d: rmdir: %v", round, err)
		}
	}
	// The end of the file system closes what is queued, after writing it.
	for i := 0; i < 50; i++ {
		e, fh := tarFile(t, fs, share.Node, fmt.Sprintf("last%d", i), mtime, 0o640)
		fs.Release(e.Node, fh)
	}
	fs.Close()
	for i := 0; i < 50; i++ {
		if st := hostStat(t, filepath.Join(dir, fmt.Sprintf("last%d", i))); st.mode&0o7777 != 0o640 {
			t.Errorf("last%d: mode %o", i, st.mode)
		}
	}
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Errorf("a handle is left open: %v", err)
	} else {
		os.Rename(dir+"-moved", dir)
	}
}
