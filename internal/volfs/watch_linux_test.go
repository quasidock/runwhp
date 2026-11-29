package volfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

var replayer = fuse.Context{PID: 9, Replay: true}

// notes collects what a session is told, for a while.
func notes(t *testing.T, s *Session, d time.Duration) []guestspec.WatchChange {
	t.Helper()
	var out []guestspec.WatchChange
	timeout := time.After(d)
	for {
		select {
		case b := <-s.Notes():
			var cs []guestspec.WatchChange
			if err := json.Unmarshal(b, &cs); err != nil {
				t.Fatal(err)
			}
			out = append(out, cs...)
		case <-timeout:
			return out
		}
	}
}

func TestNotesToOthers(t *testing.T) {
	v, _ := volume(t)
	a, b, c := session(t, v), session(t, v), session(t, v)
	a.Claimed()
	b.Claimed() // c replays nothing, and is told nothing

	e, fh := create(t, a, root, fuse.RootID, "f", 0o644)
	if _, err := a.Write(root, e.Node, fh, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	a.Write(root, e.Node, fh, 1, []byte("y")) // the same file: one modify
	a.Release(e.Node, fh)
	d, err := a.Mkdir(root, fuse.RootID, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Rename(root, fuse.RootID, "f", d.Node, "g", 0); err != nil {
		t.Fatal(err)
	}
	if err := a.Unlink(root, d.Node, "g"); err != nil {
		t.Fatal(err)
	}

	got := notes(t, b, 300*time.Millisecond)
	type op struct{ op, path, old string }
	var ops []op
	for _, g := range got {
		ops = append(ops, op{g.Op, g.Path, g.Old})
	}
	want := []op{{guestspec.WatchCreate, "f", ""}, {guestspec.WatchModify, "f", ""}, {guestspec.WatchCreate, "d", ""},
		{guestspec.WatchRename, "d/g", "f"}, {guestspec.WatchRemove, "d/g", ""}}
	if len(ops) != len(want) {
		t.Fatalf("b was told %v, want %v", ops, want)
	}
	for i := range want {
		if ops[i] != want[i] {
			t.Errorf("change %d: %v, want %v", i, ops[i], want[i])
		}
	}
	if len(got) == len(want) {
		if r := got[3]; r.Ino != e.Attr.Ino || r.Dir != d.Attr.Ino || r.OldDir != v.ino || len(r.Inos) != 2 ||
			r.Inos[0] != d.Attr.Ino || r.Inos[1] != e.Attr.Ino || len(r.OldInos) != 1 || r.OldInos[0] != e.Attr.Ino {
			t.Errorf("rename %+v", r)
		}
		if r := got[4]; r.Mode != fuse.ModeFile || r.Ino != e.Attr.Ino {
			t.Errorf("remove %+v", r)
		}
	}
	if own := notes(t, a, 100*time.Millisecond); len(own) != 0 {
		t.Errorf("a was told of its own changes: %+v", own)
	}
	if other := notes(t, c, 50*time.Millisecond); len(other) != 0 {
		t.Errorf("c, which replays nothing, was told %+v", other)
	}
}

// b replays what a did, a tree removed included, and is shown the nodes it
// knew.
func TestVolumeReplay(t *testing.T) {
	v, _ := volume(t)
	a, b := session(t, v), session(t, v)
	b.Claimed()
	d, err := a.Mkdir(root, fuse.RootID, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	e, fh := create(t, a, root, d.Node, "f", 0o644)
	a.Release(e.Node, fh)
	cs := notes(t, b, 200*time.Millisecond)
	if len(cs) != 2 {
		t.Fatalf("told %+v", cs)
	}

	// The create of d/f: missing until made, then the file.
	in := fuse.Intent{Op: fuse.IntentCreate, Mode: fuse.ModeFile, Path: cs[1].Path, Inos: cs[1].Inos}
	b.Intend(replayer, in)
	bd, err := b.Lookup(replayer, fuse.RootID, "d")
	if err != nil || bd.Node != d.Node {
		t.Fatalf("replayer's lookup of d: %+v, %v", bd, err)
	}
	if _, err := b.Lookup(replayer, bd.Node, "f"); !errors.Is(err, fuse.ENOENT) {
		t.Errorf("replayer's lookup of f before its create: %v, want ENOENT", err)
	}
	bf, err := b.Mknod(replayer, bd.Node, "f", fuse.ModeFile|0o644, 0)
	if err != nil || bf.Node != e.Node {
		t.Fatalf("replayed mknod: %+v, %v", bf, err)
	}

	// a removes the tree; b replays the file's removal through the
	// directory it knew, which is gone.
	if err := a.Unlink(root, d.Node, "f"); err != nil {
		t.Fatal(err)
	}
	if err := a.Rmdir(root, fuse.RootID, "d"); err != nil {
		t.Fatal(err)
	}
	cs = notes(t, b, 200*time.Millisecond)
	if len(cs) != 2 || cs[0].Op != guestspec.WatchRemove || cs[1].Op != guestspec.WatchRemove {
		t.Fatalf("told %+v", cs)
	}
	b.Intend(replayer, fuse.Intent{Op: fuse.IntentRemove, Mode: cs[0].Mode, Path: cs[0].Path, Inos: cs[0].Inos})
	if got, err := b.Lookup(replayer, fuse.RootID, "d"); err != nil || got.Node != bd.Node || got.Attr.Nlink == 0 {
		t.Errorf("replayer's lookup of the removed d: %+v, %v; want the node it knew, %d, with its links", got, err, bd.Node)
	}
	if got, err := b.Lookup(replayer, bd.Node, "f"); err != nil || got.Node != bf.Node {
		t.Errorf("replayer's lookup of the removed f: %+v, %v; want %d", got, err, bf.Node)
	}
	if err := b.Unlink(replayer, bd.Node, "f"); err != nil {
		t.Errorf("replayed unlink: %v", err)
	}
	b.Intend(replayer, fuse.Intent{Op: fuse.IntentRemove, Mode: cs[1].Mode, Path: cs[1].Path, Inos: cs[1].Inos})
	if got, err := b.Lookup(replayer, fuse.RootID, "d"); err != nil || got.Node != bd.Node || got.Attr.Mode&fuse.ModeType != fuse.ModeDir {
		t.Errorf("replayer's lookup of d to remove: %+v, %v", got, err)
	}
	if err := b.Rmdir(replayer, fuse.RootID, "d"); err != nil {
		t.Errorf("replayed rmdir: %v", err)
	}
	// Anyone else sees what the volume has.
	if _, err := b.Lookup(root, fuse.RootID, "d"); !errors.Is(err, fuse.ENOENT) {
		t.Errorf("another's lookup of the removed d: %v", err)
	}

	// A rename: the old name shows the file at its new name.
	e, fh = create(t, a, root, fuse.RootID, "r", 0o644)
	a.Release(e.Node, fh)
	notes(t, b, 100*time.Millisecond)
	if err := a.Rename(root, fuse.RootID, "r", fuse.RootID, "r2", 0); err != nil {
		t.Fatal(err)
	}
	cs = notes(t, b, 200*time.Millisecond)
	if len(cs) != 1 || cs[0].Op != guestspec.WatchRename {
		t.Fatalf("told %+v", cs)
	}
	b.Intend(replayer, fuse.Intent{Op: fuse.IntentRename, Mode: cs[0].Mode, Path: cs[0].Path, Old: cs[0].Old,
		Inos: cs[0].Inos, OldInos: cs[0].OldInos})
	if _, err := b.Lookup(replayer, fuse.RootID, "r2"); !errors.Is(err, fuse.ENOENT) {
		t.Errorf("replayer's lookup of the new name: %v", err)
	}
	if got, err := b.Lookup(replayer, fuse.RootID, "r"); err != nil || got.Node != e.Node {
		t.Errorf("replayer's lookup of the old name: %+v, %v", got, err)
	}
	if err := b.Rename(replayer, fuse.RootID, "r", fuse.RootID, "r2", 0); err != nil {
		t.Errorf("replayed rename: %v", err)
	}
	// The replayer's changes are told no one, as they change nothing.
	if own := notes(t, a, 100*time.Millisecond); len(own) != 0 {
		t.Errorf("a was told of b's replays: %+v", own)
	}
}

// A write replayed after the file was renamed: shown as the node the guest
// knew, or a ghost of it, and its truncate answered.
func TestVolumeReplayModifyMoved(t *testing.T) {
	v, _ := volume(t)
	a, b := session(t, v), session(t, v)
	b.Claimed()
	for _, knew := range []bool{true, false} {
		name := fmt.Sprintf("m%v", knew)
		e, fh := create(t, a, root, fuse.RootID, name, 0o644)
		if knew {
			if _, err := b.Lookup(root, fuse.RootID, name); err != nil {
				t.Fatal(err)
			}
		}
		a.Write(root, e.Node, fh, 0, []byte("x"))
		a.Release(e.Node, fh)
		cs := notes(t, b, 200*time.Millisecond)
		if err := a.Rename(root, fuse.RootID, name, fuse.RootID, name+"-moved", 0); err != nil {
			t.Fatal(err)
		}
		var m guestspec.WatchChange
		for _, c := range cs {
			if c.Op == guestspec.WatchModify {
				m = c
			}
		}
		if m.Op == "" {
			t.Fatalf("knew %v: no modify in %+v", knew, cs)
		}
		if _, err := b.Lookup(replayer, fuse.RootID, name); !errors.Is(err, fuse.ENOENT) {
			t.Fatalf("knew %v: the replayer's plain lookup: %v", knew, err)
		}
		b.Intend(replayer, fuse.Intent{Op: fuse.IntentModify, Mode: fuse.ModeFile, Path: m.Path, Inos: m.Inos})
		got, err := b.Lookup(replayer, fuse.RootID, name)
		if err != nil || got.Node != e.Node {
			t.Fatalf("knew %v: lookup with the intent: %+v, %v; want node %d", knew, got, err, e.Node)
		}
		rfh, err := b.Open(replayer, got.Node, uint32(unix.O_WRONLY))
		if err != nil {
			t.Fatalf("knew %v: open: %v", knew, err)
		}
		if _, err := b.Setattr(replayer, got.Node, fuse.SetattrIn{Valid: fuse.SetSize | fuse.SetHandle, Handle: rfh, Size: 1}); err != nil {
			t.Errorf("knew %v: truncate: %v", knew, err)
		}
		b.Release(got.Node, rfh)
	}
}
