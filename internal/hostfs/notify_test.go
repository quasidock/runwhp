package hostfs

import (
	"reflect"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestDecodeNotify(t *testing.T) {
	for _, ext := range []bool{false, true} {
		evs := []notifyEvent{
			{action: actionAdded, name: `a.txt`},
			{action: actionRenamedOld, name: `sub\é ß`},
			{action: actionRenamedNew, name: `sub\x`},
		}
		if ext {
			for i := range evs {
				evs[i].ext, evs[i].changed, evs[i].size, evs[i].attrs, evs[i].tag = true, 13e16+int64(i), int64(i*100), 0x20, 0
				evs[i].id, evs[i].dirID = uint64(i+7), 5
			}
		}
		b := encodeNotify(evs, ext)
		got, err := decodeNotify(b, ext)
		if err != nil || !reflect.DeepEqual(got, evs) {
			t.Errorf("ext %v: got %+v, %v; want %+v", ext, got, err, evs)
		}
		// A record cut short, or pointing past the buffer, is refused; what
		// came before it is kept.
		if got, err := decodeNotify(b[:len(b)-6], ext); err == nil || len(got) != 2 {
			t.Errorf("ext %v: a cut record gave %d events, %v", ext, len(got), err)
		}
		bad := append([]byte(nil), b...)
		le.PutUint32(bad[0:], uint32(len(b)+4))
		if _, err := decodeNotify(bad, ext); err == nil {
			t.Errorf("ext %v: a next offset past the end was taken", ext)
		}
	}
}

func TestAssemble(t *testing.T) {
	ev := func(action uint32, p string, id uint64) hostEvent {
		return hostEvent{action: action, path: p, id: id, mode: 0o100000, dir: "D"}
	}
	evs := []hostEvent{
		ev(actionAdded, "new", 1),
		ev(actionModified, "new", 1),
		ev(actionModified, "new", 1), // merged into the one before
		ev(actionRenamedOld, "a", 2),
		ev(actionRenamedNew, "b", 2),
		ev(actionRemoved, "sub/m", 3), // a move to another directory
		ev(actionModified, "other", 4),
		ev(actionAdded, "top/m", 3),
		ev(actionRemoved, "gone", 0),
		ev(actionRenamedOld, "lone", 5), // its new name is outside the share
		ev(actionModified, "new", 1),    // after other paths' changes: still merged
		ev(actionRemoved, "new", 1),
		ev(actionModified, "x", 0),
		ev(actionRenamedOld, "x", 0), // a modify before a rename stays apart
		ev(actionRenamedNew, "y", 0),
		ev(actionModified, "y", 0), // the change time the rename set: no change of Linux's
	}
	dirs := 0
	got := assemble(evs, true, func(*hostEvent) uint64 { dirs++; return 9 })
	type c struct{ op, path, old string }
	var ops []c
	for _, g := range got {
		ops = append(ops, c{g.Op, g.Path, g.Old})
		if !g.Delegated || g.Dir != 9 {
			t.Errorf("%+v: delegated %v, dir %d", g, g.Delegated, g.Dir)
		}
	}
	want := []c{
		{guestspec.WatchCreate, "new", ""},
		{guestspec.WatchModify, "new", ""},
		{guestspec.WatchRename, "b", "a"},
		{guestspec.WatchRename, "top/m", "sub/m"},
		{guestspec.WatchModify, "other", ""},
		{guestspec.WatchRemove, "gone", ""},
		{guestspec.WatchRemove, "lone", ""},
		{guestspec.WatchRemove, "new", ""},
		{guestspec.WatchModify, "x", ""},
		{guestspec.WatchRename, "y", "x"},
	}
	if !reflect.DeepEqual(ops, want) {
		t.Errorf("got\n%v\nwant\n%v", ops, want)
	}
	if dirs != len(got)+3 { // and the three renames' old directories
		t.Errorf("dirIno called %d times for %d changes", dirs, len(got))
	}

	// ReFS's rename of case alone: the old name removed, the new modified.
	got = assemble([]hostEvent{ev(actionRemoved, "d/case", 0), ev(actionModified, "other", 0), ev(actionModified, "d/CASE", 0)}, false, nil)
	if len(got) != 2 || got[0].Op != guestspec.WatchRename || got[0].Old != "d/case" || got[0].Path != "d/CASE" {
		t.Errorf("a rename of case alone: %+v", got)
	}

	got = assemble([]hostEvent{ev(actionRenamedOld, "case", 0), ev(actionModified, "CASE", 0)}, false, nil)
	if len(got) != 1 || got[0].Op != guestspec.WatchRename || got[0].Old != "case" || got[0].Path != "CASE" {
		t.Errorf("a rename of case alone, renamed and modified: %+v", got)
	}
	// NTFS's: removed, then renamed.
	got = assemble([]hostEvent{ev(actionRemoved, "case", 7), ev(actionRenamedOld, "case", 7), ev(actionRenamedNew, "CASE", 7)}, false, nil)
	if len(got) != 1 || got[0].Op != guestspec.WatchRename || got[0].Old != "case" || got[0].Path != "CASE" {
		t.Errorf("a rename of case alone on NTFS: %+v", got)
	}

	// A directory ReFS recorded no removal of, but a modification it is gone
	// for: removed, unless a record removes or renames it.
	gone := ev(actionRemoved, "d", 0)
	gone.gone = true
	got = assemble([]hostEvent{ev(actionRemoved, "d/f", 0), gone, gone}, false, nil)
	if len(got) != 2 || got[1].Op != guestspec.WatchRemove || got[1].Path != "d" {
		t.Errorf("a removal no record told of: %+v", got)
	}
	got = assemble([]hostEvent{gone, ev(actionRemoved, "d", 0)}, false, nil)
	if len(got) != 1 || got[0].Op != guestspec.WatchRemove {
		t.Errorf("with its record: %+v", got)
	}
	got = assemble([]hostEvent{gone, ev(actionRenamedOld, "d", 0), ev(actionRenamedNew, "e", 0)}, false, nil)
	if len(got) != 1 || got[0].Op != guestspec.WatchRename {
		t.Errorf("renamed rather: %+v", got)
	}

	// A name used again before the file shows elsewhere is no move.
	got = assemble([]hostEvent{ev(actionRemoved, "f", 8), ev(actionAdded, "f", 9), ev(actionAdded, "g", 8)}, false, nil)
	if len(got) != 3 || got[0].Op != guestspec.WatchRemove {
		t.Errorf("reused name: %+v", got)
	}
}
