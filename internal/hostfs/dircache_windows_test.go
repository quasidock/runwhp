//go:build windows

package hostfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// known reports whether runwhp takes name for missing from the directory
// at rel, without asking Windows.
func known(t *testing.T, fs *FS, rel, name string) bool {
	t.Helper()
	id := walk(t, fs, rel).Node
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.missingLocked(fs.nodes[id], name)
}

// eventually fails unless f holds within 3 seconds.
func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !f(); {
		if time.Now().After(end) {
			t.Fatalf("%s: not within 3 s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func lookupErr(fs *FS, parent uint64, name string) error {
	e, err := fs.Lookup(ctx, parent, name)
	if err == nil {
		fs.Forget(e.Node, 1)
	}
	return err
}

func newFile(t *testing.T, fs *FS, parent uint64, name string) {
	t.Helper()
	e, fh, err := fs.Create(ctx, parent, name, fuse.OWronly|fuse.OExcl, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fs.Release(e.Node, fh)
}

// Names missing from a directory the guest made are known so, until the
// guest or another program puts them there.
func TestDirCacheMissing(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	changes := watching(t, fs)
	// told waits until the watcher has told of all that was done so far. A
	// name it tells of once the guest has removed it could be another
	// program's, and has the directory forgotten.
	marks := 0
	told := func() {
		t.Helper()
		marks++
		name := fmt.Sprintf("mark%d", marks)
		write(t, filepath.Join(dir, name), "x")
		expect(t, changes, guestspec.WatchCreate, name)
	}

	d, err := fs.Mkdir(ctx, share.Node, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if !known(t, fs, "0/d", "a") {
		t.Fatal("a name in a new directory is not known missing")
	}
	if err := lookupErr(fs, d.Node, "a"); !errors.Is(err, fuse.ENOENT) {
		t.Fatalf("lookup of a: %v", err)
	}
	newFile(t, fs, d.Node, "a")
	if known(t, fs, "0/d", "a") || lookupErr(fs, d.Node, "a") != nil {
		t.Fatal("the guest's new file is missing")
	}
	// The directory tells case apart only as Windows does.
	if lookupErr(fs, d.Node, "A") != nil {
		t.Fatal("A is missing, beside a")
	}
	if _, err := fs.Mkdir(ctx, d.Node, "sub", 0o755); err != nil {
		t.Fatal(err)
	}
	if !known(t, fs, "0/d/sub", "x") || known(t, fs, "0/d", "sub") {
		t.Fatal("a new subdirectory is not known")
	}
	told()
	if err := fs.Unlink(ctx, d.Node, "A"); err != nil {
		t.Fatal(err)
	}
	if !known(t, fs, "0/d", "a") {
		t.Fatal("an unlinked name is not known missing")
	}
	// A link and a rename put names in, and take them out.
	newFile(t, fs, d.Node, "b")
	b := walk(t, fs, "0/d/b")
	if _, err := fs.Link(ctx, b.Node, d.Node, "c"); err != nil {
		t.Fatal(err)
	}
	told()
	if err := fs.Rename(ctx, d.Node, "b", d.Node, "e", 0); err != nil {
		t.Fatal(err)
	}
	if !known(t, fs, "0/d", "b") || known(t, fs, "0/d", "c") || known(t, fs, "0/d", "e") {
		t.Fatal("link and rename")
	}

	// Another program's file is found, once the watcher tells of it.
	write(t, filepath.Join(dir, "d", "host"), "x")
	eventually(t, "the host's file", func() bool { return lookupErr(fs, d.Node, "host") == nil })
	if known(t, fs, "0/d", "y") {
		t.Fatal("a directory another program changed is still known")
	}

	// The guest moving a directory forgets every directory.
	if _, err := fs.Mkdir(ctx, share.Node, "f", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.Rename(ctx, d.Node, "sub", share.Node, "moved", 0); err != nil {
		t.Fatal(err)
	}
	if known(t, fs, "0/f", "x") || known(t, fs, "0/moved", "x") {
		t.Fatal("a directory moved, and others still known")
	}
}

// A name the watcher saw appear that runwhp did not put there makes it
// ask Windows again, even if the watcher took it for the guest's.
func TestDirCacheNameAppeared(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	watching(t, fs)
	if _, err := fs.Mkdir(ctx, share.Node, "d", 0o755); err != nil {
		t.Fatal(err)
	}
	d := walk(t, fs, "0/d")
	newFile(t, fs, d.Node, "mine")
	root := string(ntPath(fs.shares[0].win))
	fs.nameAppeared(&hostEvent{action: actionAdded, full: root + `\d\MINE`})
	if !known(t, fs, "0/d", "x") {
		t.Fatal("the guest's own name forgot the directory")
	}
	fs.nameAppeared(&hostEvent{action: actionAdded, full: root + `\d\theirs`})
	if known(t, fs, "0/d", "x") {
		t.Fatal("a name runwhp did not know of left the directory known")
	}
}

// Nothing is known of directories but while every share is watched.
func TestDirCacheWatchEnds(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	if _, err := fs.Mkdir(ctx, share.Node, "unwatched", 0o755); err != nil {
		t.Fatal(err)
	}
	if known(t, fs, "0/unwatched", "x") {
		t.Fatal("known with no watcher")
	}
	c, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		fs.Watch(c, func([]guestspec.WatchChange) {})
	}()
	eventually(t, "the watch", fs.dirsCached)
	if _, err := fs.Mkdir(ctx, share.Node, "d", 0o755); err != nil {
		t.Fatal(err)
	}
	if !known(t, fs, "0/d", "x") {
		t.Fatal("not known while watched")
	}
	cancel()
	<-done
	if known(t, fs, "0/d", "x") || len(fs.dirs) != 0 {
		t.Fatal("known after the watch ended")
	}
}

// A directory's attributes are kept, moved on with the guest's changes in
// it, and dropped by others'.
func TestDirAttrKept(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	watching(t, fs)
	d, err := fs.Mkdir(ctx, share.Node, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	n := fs.nodes[d.Node]
	fs.mu.Unlock()
	kept := func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return !n.dattrAt.IsZero()
	}
	a, err := fs.Getattr(ctx, d.Node)
	if err != nil {
		t.Fatal(err)
	}
	if !kept() {
		t.Fatal("not kept")
	}
	time.Sleep(20 * time.Millisecond)
	newFile(t, fs, d.Node, "a")
	b, err := fs.Getattr(ctx, d.Node)
	if err != nil || !kept() {
		t.Fatal(err)
	}
	if !b.Mtime.After(a.Mtime) || !b.Ctime.After(a.Ctime) {
		t.Errorf("times after a create: mtime %v ctime %v, before %v %v", b.Mtime, b.Ctime, a.Mtime, a.Ctime)
	}
	// Windows' own times, once asked again, are no earlier.
	fs.dropDirAttr(n)
	time.Sleep(20 * time.Millisecond)
	w, err := fs.Getattr(ctx, d.Node)
	if err != nil {
		t.Fatal(err)
	}
	if w.Mtime.Before(a.Mtime) {
		t.Errorf("Windows' mtime %v before the first %v", w.Mtime, a.Mtime)
	}
	// The guest's change to the directory is seen at once.
	if _, err := fs.Setattr(ctx, d.Node, fuse.SetattrIn{Valid: fuse.SetMode, Mode: 0o700}); err != nil {
		t.Fatal(err)
	}
	if b, _ := fs.Getattr(ctx, d.Node); b.Mode&0o777 != 0o700 {
		t.Errorf("mode %o after chmod", b.Mode&0o777)
	}
	// Another program's change in it drops them.
	if _, err := fs.Getattr(ctx, d.Node); err != nil || !kept() {
		t.Fatal("not kept again", err)
	}
	write(t, filepath.Join(dir, "d", "host"), "x")
	eventually(t, "the host's change", func() bool { return !kept() })
	// So does time.
	fs.Getattr(ctx, d.Node)
	fs.mu.Lock()
	n.dattrAt = n.dattrAt.Add(-dirAttrFor - time.Millisecond)
	n.dattr.Mode = 0
	fs.mu.Unlock()
	if b, _ := fs.Getattr(ctx, d.Node); b.Mode == 0 {
		t.Error("kept past dirAttrFor")
	}
}

// Kept names and attributes hold up to the guest changing a directory
// from several vCPUs at once: run with -race.
func TestDirCacheConcurrent(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	watching(t, fs)
	d, err := fs.Mkdir(ctx, share.Node, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := range 50 {
				name := fmt.Sprintf("f%d-%d", w, i)
				if err := lookupErr(fs, d.Node, name); !errors.Is(err, fuse.ENOENT) {
					t.Errorf("%s: %v", name, err)
					return
				}
				e, fh, err := fs.Create(ctx, d.Node, name, fuse.OWronly|fuse.OExcl, 0o644)
				if err != nil {
					t.Error(err)
					return
				}
				fs.Release(e.Node, fh)
				fs.Getattr(ctx, d.Node)
				if i%3 == 0 {
					if err := fs.Unlink(ctx, d.Node, name); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	wg.Wait()
	fs.drainCloses()
	ents, err := os.ReadDir(filepath.Join(dir, "d"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if lookupErr(fs, d.Node, e.Name()) != nil {
			t.Errorf("%s: missing, yet on the host", e.Name())
		}
	}
	if len(ents) != 4*33 {
		t.Errorf("%d files, want %d", len(ents), 4*33)
	}
}
