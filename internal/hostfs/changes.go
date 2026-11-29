package hostfs

import (
	"strings"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// hostEvent is a change the host made to a share, as the watcher saw it:
// one of ReadDirectoryChangesW's records, with the guest's names, and known
// not to be the guest's own change.
type hostEvent struct {
	share  int
	action uint32
	path   string // relative to the share's root, "/" between the guest's names
	mode   uint32 // the file's type, or 0 if unknown
	ino    uint64 // the file's inode number, or 0 if unknown
	dir    string // the host path of the directory it is in
	full   string // and its own
	dirIno uint64 // that directory's inode number, or 0 to look it up
	size   int64
	id     uint64 // the file's 64-bit id, which pairs a move's two records, or 0
	// gone marks a removal no record told of, but that the directory's
	// modification, which it can no longer be found for, shows: ReFS records
	// no removal of a directory a handle was open on as it went.
	gone bool
}

// assemble turns events, in the order the host made them, into changes:
// the two records of a rename, or of a move to another directory, become
// one rename, and a file written to several times, with nothing done to its
// name meanwhile, one change. dirIno gives an event's directory's inode
// number when it has none.
func assemble(evs []hostEvent, delegated bool, dirIno func(*hostEvent) uint64) []guestspec.WatchChange {
	var out []guestspec.WatchChange
	type at struct {
		share int
		path  string
	}
	modified := map[at]int{} // a path's pending modify, by index in out
	// renamed holds the paths a rename has just given a file: Windows records
	// the change time the rename sets as a modification, which Linux makes
	// none of.
	renamed := map[at]bool{}
	used := make([]bool, len(evs))
	// A removal no record told of gives way to one a record tells of, or
	// to a rename, and is told once.
	recorded := map[at]bool{}
	for _, e := range evs {
		if !e.gone && (e.action == actionRemoved || e.action == actionRenamedOld) {
			recorded[at{e.share, e.path}] = true
		}
	}
	add := func(e *hostEvent, op string, from *hostEvent) {
		old := ""
		if from != nil {
			old = from.path
		}
		c := guestspec.WatchChange{Op: op, Share: e.share, Delegated: delegated, Path: e.path, Old: old,
			Mode: e.mode, Ino: e.ino, Size: e.size, Dir: e.dirIno}
		key := func(p string) at { return at{e.share, p} }
		if op == guestspec.WatchModify {
			if renamed[key(e.path)] {
				return
			}
			if i, ok := modified[key(e.path)]; ok {
				out[i].Size = e.size
				return
			}
			modified[key(e.path)] = len(out)
		} else {
			delete(modified, key(e.path))
			if old != "" {
				delete(modified, key(old))
			}
			delete(renamed, key(old))
			renamed[key(e.path)] = op == guestspec.WatchRename
		}
		if c.Dir == 0 && dirIno != nil {
			c.Dir = dirIno(e)
		}
		if from != nil {
			if c.OldDir = from.dirIno; c.OldDir == 0 && dirIno != nil {
				c.OldDir = dirIno(from)
			}
		}
		out = append(out, c)
	}
	for i := range evs {
		if used[i] {
			continue
		}
		e := &evs[i]
		if e.gone {
			if recorded[at{e.share, e.path}] {
				continue
			}
			recorded[at{e.share, e.path}] = true
			add(e, guestspec.WatchRemove, nil)
			continue
		}
		switch e.action {
		case actionRenamedOld:
			if i+1 < len(evs) && !used[i+1] && evs[i+1].action == actionRenamedNew && evs[i+1].share == e.share {
				used[i+1] = true
				add(&evs[i+1], guestspec.WatchRename, e)
				continue
			}
			if j := caseOf(evs, used, i); j >= 0 {
				used[j] = true
				add(&evs[j], guestspec.WatchRename, e)
				continue
			}
			add(e, guestspec.WatchRemove, nil)
		case actionRemoved:
			if j := caseOf(evs, used, i); j >= 0 {
				// ReFS records a rename that changes only case as the old
				// name removed and the new one modified, or renamed and
				// modified.
				used[j] = true
				add(&evs[j], guestspec.WatchRename, e)
				continue
			}
			if renamedNext(evs, used, i) {
				// NTFS records the same as the old name removed, then
				// renamed: the removal is the rename's.
				continue
			}
			if e.id != 0 {
				// A move to another directory: removed here, added there.
				if j := pairOf(evs, used, i); j >= 0 {
					used[j] = true
					add(&evs[j], guestspec.WatchRename, e)
					continue
				}
			}
			add(e, guestspec.WatchRemove, nil)
		case actionAdded, actionRenamedNew:
			add(e, guestspec.WatchCreate, nil)
		case actionModified:
			add(e, guestspec.WatchModify, nil)
		}
	}
	return out
}

// caseOf finds a modification, later in evs, of the name evs[i] removed,
// spelt otherwise but for case, and nothing done to either name between.
func caseOf(evs []hostEvent, used []bool, i int) int {
	for j := i + 1; j < len(evs); j++ {
		f := &evs[j]
		if used[j] || f.share != evs[i].share || !strings.EqualFold(f.path, evs[i].path) {
			continue
		}
		if f.action == actionModified && f.path != evs[i].path {
			return j
		}
		return -1
	}
	return -1
}

// renamedNext reports whether the next record of the name evs[i] removed
// renames it to a name spelt otherwise but for case.
func renamedNext(evs []hostEvent, used []bool, i int) bool {
	for j := i + 1; j < len(evs); j++ {
		f := &evs[j]
		if used[j] || f.share != evs[i].share || !strings.EqualFold(f.path, evs[i].path) {
			continue
		}
		return f.action == actionRenamedOld && f.path == evs[i].path && j+1 < len(evs) &&
			evs[j+1].action == actionRenamedNew && strings.EqualFold(evs[j+1].path, f.path)
	}
	return false
}

// pairOf finds the record that adds the file evs[i] removed, later in evs.
func pairOf(evs []hostEvent, used []bool, i int) int {
	for j := i + 1; j < len(evs); j++ {
		f := &evs[j]
		if used[j] || f.share != evs[i].share {
			continue
		}
		if f.path == evs[i].path {
			return -1 // the name is used again before the file shows elsewhere
		}
		if f.action == actionAdded && f.id == evs[i].id {
			return j
		}
	}
	return -1
}
