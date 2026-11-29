//go:build windows

package hostfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

var replayer = fuse.Context{UID: 0, GID: 0, PID: 66, Replay: true}

func intend(t *testing.T, fs *FS, op fuse.IntentOp, mode uint32, p, old string) {
	t.Helper()
	if err := fs.Intend(replayer, fuse.Intent{Op: op, Mode: mode, Path: p, Old: old}); err != nil {
		t.Fatalf("intend %s %s: %v", op, p, err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// The replayer's requests answer as the change already made on the host
// would have them before it, and change nothing on the host.
func TestReplay(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "sub", "kept"), "kept")
	fs := newFS(t, Share{Path: dir, Target: "/w"})
	share := walk(t, fs, "0")
	sub := walk(t, fs, "0/sub")

	// A file the host made: missing until made, then the host's file.
	write(t, filepath.Join(dir, "new.txt"), "hello")
	intend(t, fs, fuse.IntentCreate, fuse.ModeFile, "0/new.txt", "")
	_, err := fs.Lookup(replayer, share.Node, "new.txt")
	wantErr(t, "replayer's lookup before the create", err, fuse.ENOENT)
	if _, err := fs.Lookup(ctx, share.Node, "new.txt"); err != nil {
		t.Errorf("anyone else's lookup: %v", err)
	}
	e, err := fs.Mknod(replayer, share.Node, "new.txt", fuse.ModeFile|0o644, 0)
	if err != nil {
		t.Fatalf("replayed mknod: %v", err)
	}
	if e.Attr.Size != 5 || e.Attr.Ino&ghostIno != 0 {
		t.Errorf("replayed mknod gave size %d, ino %#x; want the host's file", e.Attr.Size, e.Attr.Ino)
	}
	if got := readAll(t, fs, e.Node); got != "hello" {
		t.Errorf("content %q", got)
	}
	// The intent is spent: the name is there now, even to the replayer.
	if _, err := fs.Lookup(replayer, share.Node, "new.txt"); err != nil {
		t.Errorf("replayer's lookup after the create: %v", err)
	}
	_, err = fs.Mknod(replayer, share.Node, "new.txt", fuse.ModeFile|0o644, 0)
	wantErr(t, "a create with no intent", err, fuse.EPERM)

	// A directory made, and one made and removed again: a node of the type
	// asked for.
	os.Mkdir(filepath.Join(dir, "d"), 0o755)
	intend(t, fs, fuse.IntentCreate, fuse.ModeDir, "0/d", "")
	if e, err := fs.Mkdir(replayer, share.Node, "d", 0o755); err != nil || e.Attr.Mode&fuse.ModeType != fuse.ModeDir {
		t.Errorf("replayed mkdir: %+v, %v", e.Attr, err)
	}
	intend(t, fs, fuse.IntentCreate, fuse.ModeFile, "0/ghost", "")
	g, err := fs.Mknod(replayer, share.Node, "ghost", fuse.ModeFile|0o644, 0)
	if err != nil || g.Attr.Ino&ghostIno == 0 || g.Attr.Mode&fuse.ModeType != fuse.ModeFile {
		t.Errorf("replayed mknod of a file gone again: %+v, %v", g.Attr, err)
	}
	if exists(filepath.Join(dir, "ghost")) {
		t.Error("the replay made the ghost on the host")
	}

	// A file removed: still there to the replayer, and its unlink touches
	// nothing.
	write(t, filepath.Join(dir, "gone"), "x")
	os.Remove(filepath.Join(dir, "gone"))
	intend(t, fs, fuse.IntentRemove, fuse.ModeFile, "0/gone", "")
	if e, err := fs.Lookup(replayer, share.Node, "gone"); err != nil || e.Node == 0 {
		t.Errorf("replayer's lookup of a removed file: %+v, %v", e, err)
	}
	if err := fs.Unlink(replayer, share.Node, "gone"); err != nil {
		t.Errorf("replayed unlink: %v", err)
	}
	intend(t, fs, fuse.IntentRemove, fuse.ModeFile, "0/sub/kept", "")
	if err := fs.Unlink(replayer, sub.Node, "kept"); err != nil {
		t.Errorf("replayed unlink: %v", err)
	}
	if !exists(filepath.Join(dir, "sub", "kept")) {
		t.Error("a replayed unlink removed the host's file")
	}
	err = fs.Rmdir(replayer, share.Node, "sub")
	wantErr(t, "an rmdir with no intent", err, fuse.EPERM)

	// A rename: the old name shows the file at its new name; the node moves.
	write(t, filepath.Join(dir, "a"), "renamed")
	known := walk(t, fs, "0/a")
	os.Rename(filepath.Join(dir, "a"), filepath.Join(dir, "sub", "b"))
	intend(t, fs, fuse.IntentRename, fuse.ModeFile, "0/sub/b", "0/a")
	_, err = fs.Lookup(replayer, sub.Node, "b")
	wantErr(t, "replayer's lookup of the new name", err, fuse.ENOENT)
	if err := fs.Rename(replayer, share.Node, "a", sub.Node, "b", 0); err != nil {
		t.Fatalf("replayed rename: %v", err)
	}
	if got := readAll(t, fs, known.Node); got != "renamed" {
		t.Errorf("the node the guest knew reads %q after the rename", got)
	}
	// Its dentry expired: the replayer looks up the old name, and is shown
	// the node it knows.
	write(t, filepath.Join(dir, "k"), "k")
	known = walk(t, fs, "0/k")
	os.Rename(filepath.Join(dir, "k"), filepath.Join(dir, "k2"))
	intend(t, fs, fuse.IntentRename, fuse.ModeFile, "0/k2", "0/k")
	if e, err := fs.Lookup(replayer, share.Node, "k"); err != nil || e.Node != known.Node {
		t.Errorf("replayer's lookup of a known file's old name: node %d, %v; want %d", e.Node, err, known.Node)
	}
	if err := fs.Rename(replayer, share.Node, "k", share.Node, "k2", 0); err != nil {
		t.Fatalf("replayed rename: %v", err)
	}
	if got := readAll(t, fs, known.Node); got != "k" {
		t.Errorf("the known node reads %q after the rename", got)
	}
	// Not looked up first: the rename finds the node it moves.
	write(t, filepath.Join(dir, "c"), "c")
	os.Rename(filepath.Join(dir, "c"), filepath.Join(dir, "c2"))
	intend(t, fs, fuse.IntentRename, fuse.ModeFile, "0/c2", "0/c")
	e, err = fs.Lookup(replayer, share.Node, "c")
	if err != nil || e.Attr.Size != 1 {
		t.Fatalf("replayer's lookup of the old name: %+v, %v", e.Attr, err)
	}
	if err := fs.Rename(replayer, share.Node, "c", share.Node, "c2", 0); err != nil {
		t.Fatalf("replayed rename: %v", err)
	}
	if got := readAll(t, fs, e.Node); got != "c" {
		t.Errorf("the old name's node reads %q after the rename", got)
	}
	if !exists(filepath.Join(dir, "c2")) || exists(filepath.Join(dir, "c")) {
		t.Error("a replayed rename changed the host")
	}

	// A modify: opened without a host handle, and its truncate answered
	// with the file as it is.
	f := walk(t, fs, "0/new.txt")
	write(t, filepath.Join(dir, "new.txt"), "longer now")
	fh, err := fs.Open(replayer, f.Node, fuse.OWronly)
	if err != nil {
		t.Fatalf("replayer's open: %v", err)
	}
	a, err := fs.Setattr(replayer, f.Node, fuse.SetattrIn{Valid: fuse.SetSize | fuse.SetHandle, Handle: fh, Size: 0})
	if err != nil || a.Size != 10 {
		t.Errorf("replayed truncate: size %d, %v; want the host's 10", a.Size, err)
	}
	fs.Release(f.Node, fh)
	if b, _ := os.ReadFile(filepath.Join(dir, "new.txt")); string(b) != "longer now" {
		t.Errorf("a replayed truncate changed the host's file to %q", b)
	}
}

// A tree the host removed: the replayer walks to each file through the
// directories the guest knew, and is shown each as the guest knew it.
func TestReplayRemovedTree(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "d", "e", "f"), "x")
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0")
	d, e, f := walk(t, fs, "0/d"), walk(t, fs, "0/d/e"), walk(t, fs, "0/d/e/f")
	if err := os.RemoveAll(filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	intend(t, fs, fuse.IntentRemove, 0, "0/d/e/f", "")
	got, err := fs.Lookup(replayer, share.Node, "d")
	if err != nil || got.Node != d.Node || got.Attr.Mode&fuse.ModeType != fuse.ModeDir {
		t.Fatalf("replayer's lookup of a removed directory on the way: %+v, %v; want node %d, a directory", got, err, d.Node)
	}
	if got, err = fs.Lookup(replayer, d.Node, "e"); err != nil || got.Node != e.Node {
		t.Fatalf("lookup of e: %+v, %v", got, err)
	}
	if got, err = fs.Lookup(replayer, e.Node, "f"); err != nil || got.Node != f.Node || got.Attr.Mode&fuse.ModeType != fuse.ModeFile {
		t.Fatalf("lookup of the removed file: %+v, %v", got, err)
	}
	if err := fs.Unlink(replayer, e.Node, "f"); err != nil {
		t.Fatal(err)
	}
	// The directory, its type unknown to the host: shown as the guest knew it.
	intend(t, fs, fuse.IntentRemove, 0, "0/d/e", "")
	if got, err = fs.Lookup(replayer, d.Node, "e"); err != nil || got.Attr.Mode&fuse.ModeType != fuse.ModeDir {
		t.Errorf("lookup of the removed directory: %+v, %v", got, err)
	}
	// One the guest never knew: a ghost directory on the way.
	intend(t, fs, fuse.IntentRemove, 0, "0/x/y", "")
	if got, err = fs.Lookup(replayer, share.Node, "x"); err != nil || got.Attr.Mode&fuse.ModeType != fuse.ModeDir || got.Attr.Ino&ghostIno == 0 {
		t.Errorf("lookup of an unknown removed directory on the way: %+v, %v", got, err)
	}
	// Anyone else sees what the host has.
	_, err = fs.Lookup(ctx, share.Node, "d")
	wantErr(t, "another's lookup of the removed directory", err, fuse.ENOENT)
}

// A read-only share takes replays: they change nothing.
func TestReplayReadOnly(t *testing.T) {
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir, ReadOnly: true})
	share := walk(t, fs, "0")
	write(t, filepath.Join(dir, "f"), "x")
	intend(t, fs, fuse.IntentCreate, fuse.ModeFile, "0/f", "")
	if _, err := fs.Mknod(replayer, share.Node, "f", fuse.ModeFile|0o644, 0); err != nil {
		t.Errorf("replayed mknod on a read-only share: %v", err)
	}
	f := walk(t, fs, "0/f")
	fh, err := fs.Open(replayer, f.Node, fuse.OWronly)
	if err != nil {
		t.Fatalf("replayer's open for writing: %v", err)
	}
	if _, err := fs.Setattr(replayer, f.Node, fuse.SetattrIn{Valid: fuse.SetSize, Size: 1}); err != nil {
		t.Errorf("replayed truncate: %v", err)
	}
	fs.Release(f.Node, fh)
}

func TestIntendResolves(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "file"), "x")
	fs := newFS(t, Share{Path: dir}, Share{Path: filepath.Join(dir, "file"), File: true})
	for _, tc := range []struct {
		path string
		want error
	}{
		{"0/a", nil}, {"0/a/b", nil}, {"2/a", fuse.ENOENT}, {"x/a", fuse.ENOENT}, {"0", fuse.EINVAL},
		{"0/../a", fuse.EINVAL}, {"0//a", fuse.EINVAL}, {"1/a", fuse.ENOTDIR},
	} {
		err := fs.Intend(replayer, fuse.Intent{Op: fuse.IntentCreate, Mode: fuse.ModeFile, Path: tc.path})
		if tc.want == nil && err != nil || tc.want != nil && err != tc.want {
			t.Errorf("intent for %q: %v, want %v", tc.path, err, tc.want)
		}
	}
}

// A file looked up again is its node, without opening it where its id does
// not fit in 64 bits; a file made anew under its name is another node.
func TestLookupKnownByName(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "f"), "one")
	fs := newFS(t, Share{Path: dir})
	a := walk(t, fs, "0/f")
	if b := walk(t, fs, "0/f"); b.Node != a.Node || b.Attr.Ino != a.Attr.Ino {
		t.Errorf("looked up again: node %d ino %d, want %d %d", b.Node, b.Attr.Ino, a.Node, a.Attr.Ino)
	}
	if g, err := fs.Getattr(ctx, a.Node); err != nil || g.Ino != a.Attr.Ino || g.Size != 3 {
		t.Errorf("getattr: %+v, %v", g, err)
	}
	os.Remove(filepath.Join(dir, "f"))
	time.Sleep(20 * time.Millisecond) // a creation time of its own
	write(t, filepath.Join(dir, "f"), "second")
	if c := walk(t, fs, "0/f"); c.Node == a.Node || c.Attr.Size != 6 {
		t.Errorf("made anew: node %d size %d; want a node other than %d", c.Node, c.Attr.Size, a.Node)
	}
}
