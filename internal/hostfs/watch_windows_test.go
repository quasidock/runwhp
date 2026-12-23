//go:build windows

package hostfs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hosttest"
)

// watching starts fs's watcher and returns its changes as they come.
func watching(t *testing.T, fs *FS) <-chan guestspec.WatchChange {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := make(chan guestspec.WatchChange, 1024)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fs.Watch(ctx, func(cs []guestspec.WatchChange) {
			for _, ch := range cs {
				c <- ch
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	time.Sleep(50 * time.Millisecond) // the watches are set up
	return c
}

// expect waits for a change to path with op, skipping others, and fails
// after a while.
func expect(t *testing.T, c <-chan guestspec.WatchChange, op, path string) guestspec.WatchChange {
	t.Helper()
	timeout := time.After(3 * time.Second)
	var seen []string
	for {
		select {
		case ch := <-c:
			if ch.Op == op && ch.Path == path {
				return ch
			}
			seen = append(seen, ch.Op+" "+ch.Path)
		case <-timeout:
			t.Fatalf("no %s %q; saw %v", op, path, seen)
		}
	}
}

// quiet fails if any change comes within d.
func quiet(t *testing.T, c <-chan guestspec.WatchChange, d time.Duration, what string) {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case ch := <-c:
			t.Errorf("%s: unexpected change %+v", what, ch)
		case <-timeout:
			return
		}
	}
}

// hostDoes makes a change on the host, again while something, such as a
// virus scanner looking at a file just written, holds what it changes.
func hostDoes(t *testing.T, change func() error) {
	t.Helper()
	var err error
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err = change(); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func TestWatchHostChanges(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "sub", "old"), "x")
	fs := newFS(t, Share{Path: dir})
	c := watching(t, fs)

	write(t, filepath.Join(dir, "a.txt"), "hello")
	ch := expect(t, c, guestspec.WatchCreate, "a.txt")
	if ch.Mode != fuse.ModeFile || ch.Ino == 0 || ch.Dir == 0 {
		t.Errorf("create: mode %o, ino %d, dir %d", ch.Mode, ch.Ino, ch.Dir)
	}
	if root := walk(t, fs, "0"); ch.Dir != root.Attr.Ino {
		t.Errorf("create's dir %d, want the share root's %d", ch.Dir, root.Attr.Ino)
	}
	if f := walk(t, fs, "0/a.txt"); ch.Ino != f.Attr.Ino {
		t.Errorf("create's ino %d, want %d", ch.Ino, f.Attr.Ino)
	}
	hostDoes(t, func() error { return os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello again"), 0o644) })
	expect(t, c, guestspec.WatchModify, "a.txt")
	hostDoes(t, func() error { return os.Mkdir(filepath.Join(dir, "d"), 0o755) })
	if ch := expect(t, c, guestspec.WatchCreate, "d"); ch.Mode != fuse.ModeDir {
		t.Errorf("mkdir: mode %o", ch.Mode)
	}
	hostDoes(t, func() error { return os.Rename(filepath.Join(dir, "sub", "old"), filepath.Join(dir, "sub", "new")) })
	if ch := expect(t, c, guestspec.WatchRename, "sub/new"); ch.Old != "sub/old" {
		t.Errorf("rename from %q", ch.Old)
	}
	hosttest.Remove(t, filepath.Join(dir, "a.txt"))
	expect(t, c, guestspec.WatchRemove, "a.txt")
	// A name Windows forbids shows as the guest names it.
	write(t, filepath.Join(dir, "q"+string(rune(0xf000+'?'))), "")
	expect(t, c, guestspec.WatchCreate, "q?")
}

// The guest's own changes, through hostfs, raise none; a host change to a
// file the guest wrote just before does.
func TestWatchOwnChanges(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	c := watching(t, fs)

	e, fh, err := fs.Create(ctx, share.Node, "mine", fuse.OWronly, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := fs.Write(ctx, e.Node, fh, int64(i*8), []byte("abcdefgh")); err != nil {
			t.Fatal(err)
		}
	}
	fs.Release(e.Node, fh)
	if _, err := fs.Setattr(ctx, e.Node, fuse.SetattrIn{Valid: fuse.SetSize, Size: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Mkdir(ctx, share.Node, "dir", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.Rename(ctx, share.Node, "mine", walk(t, fs, "0/dir").Node, "moved", 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(ctx, walk(t, fs, "0/dir").Node, "moved"); err != nil {
		t.Fatal(err)
	}
	// A directory the guest knows, removed by the guest: on ReFS, the host
	// may record its parent only modified, which the watcher looks at again
	// for a removal it should tell of.
	if err := fs.Rmdir(ctx, share.Node, "dir"); err != nil {
		t.Fatal(err)
	}
	quiet(t, c, 2500*time.Millisecond, "the guest's own changes")

	// The host writes to a file the guest wrote to a moment before.
	e, fh, err = fs.Create(ctx, share.Node, "both", fuse.OWronly, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fs.Write(ctx, e.Node, fh, 0, []byte("guest"))
	fs.Release(e.Node, fh)
	time.Sleep(50 * time.Millisecond)
	os.WriteFile(filepath.Join(dir, "both"), []byte("host"), 0o644)
	expect(t, c, guestspec.WatchModify, "both")
}

// The guest writes to a file, then moves it and removes it, as an editor
// saving through a temporary name does, many times: a record of the write
// statted as the move or the removal runs sees the change time either sets,
// on ReFS, which is the guest's too.
func TestWatchOwnMoveRace(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	c := watching(t, fs)
	for i := range 300 {
		name, sub := fmt.Sprintf("mine%d", i), fmt.Sprintf("dd%d", i)
		e, fh, err := fs.Create(ctx, share.Node, name, fuse.OWronly, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fs.Write(ctx, e.Node, fh, 0, []byte("x\n"))
		fs.Release(e.Node, fh)
		if fh, err = fs.Open(ctx, e.Node, fuse.OWronly|fuse.OAppend); err != nil {
			t.Fatal(err)
		}
		fs.Write(ctx, e.Node, fh, 2, []byte("y\n"))
		fs.Release(e.Node, fh)
		d, err := fs.Mkdir(ctx, share.Node, sub, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if err := fs.Rename(ctx, share.Node, name, d.Node, "m", 0); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unlink(ctx, d.Node, "m"); err != nil {
			t.Fatal(err)
		}
		if err := fs.Rmdir(ctx, share.Node, sub); err != nil {
			t.Fatal(err)
		}
	}
	quiet(t, c, 2500*time.Millisecond, "the guest's own changes")
}

func TestWatchFileShare(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "conf"), "a")
	fs := newFS(t, Share{Path: filepath.Join(dir, "conf"), File: true})
	c := watching(t, fs)
	write(t, filepath.Join(dir, "other"), "x")
	os.WriteFile(filepath.Join(dir, "conf"), []byte("b"), 0o644)
	ch := expect(t, c, guestspec.WatchModify, "")
	if ch.Share != 0 {
		t.Errorf("share %d", ch.Share)
	}
	// Replaced, as an editor saves it.
	write(t, filepath.Join(dir, "conf.tmp"), "c")
	os.Rename(filepath.Join(dir, "conf.tmp"), filepath.Join(dir, "conf"))
	expect(t, c, guestspec.WatchModify, "")
	quiet(t, c, 300*time.Millisecond, "a file share's directory's other files")
}

// Watch ends with its context, and when a share's directory goes.
func TestWatchEnds(t *testing.T) {
	dir := testDir(t)
	sub := filepath.Join(dir, "s")
	os.Mkdir(sub, 0o755)
	fs := newFS(t, Share{Path: sub})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan WatchStats)
	go func() { done <- fs.Watch(ctx, func([]guestspec.WatchChange) {}) }()
	time.Sleep(50 * time.Millisecond)
	if err := os.RemoveAll(sub); err != nil && !strings.Contains(err.Error(), "denied") {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Watch did not return")
	}
}

// TestWatchEndsBeforeRead ends a watch between its look at the context and
// its read, which the cancel that ends it came too early for: the watch
// then waited for a change to come.
func TestWatchEndsBeforeRead(t *testing.T) {
	fs := newFS(t, Share{Path: testDir(t)})
	ctx, cancel := context.WithCancel(context.Background())
	beforeWatchRead = func() {
		cancel()
		time.Sleep(50 * time.Millisecond) // for the cancel to reach Windows
	}
	defer func() { beforeWatchRead = nil }()
	done := make(chan WatchStats, 1)
	go func() { done <- fs.Watch(ctx, func([]guestspec.WatchChange) {}) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still watching 5 s after its context ended")
	}
}

// A directory removed while a program held it open, which ReFS records no
// removal of, is removed in the guest all the same.
func TestWatchRemovedWhileOpen(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "d", "f"), "x")
	fs := newFS(t, Share{Path: dir})
	walk(t, fs, "0/d/f") // the guest knows it
	c := watching(t, fs)
	p, _ := windows.UTF16PtrFromString(filepath.Join(dir, "d"))
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	windows.CloseHandle(h)
	expect(t, c, guestspec.WatchRemove, "d/f")
	expect(t, c, guestspec.WatchRemove, "d")
}
