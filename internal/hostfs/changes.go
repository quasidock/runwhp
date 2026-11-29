package hostfs

import "github.com/quasidock/runwhp/internal/guestspec"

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
	dirIno uint64 // that directory's inode number, or 0 to look it up
	size   int64
	id     uint64 // the file's 64-bit id, which pairs a move's two records, or 0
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
	used := make([]bool, len(evs))
	add := func(e *hostEvent, op string, from *hostEvent) {
		old := ""
		if from != nil {
			old = from.path
		}
		c := guestspec.WatchChange{Op: op, Share: e.share, Delegated: delegated, Path: e.path, Old: old,
			Mode: e.mode, Ino: e.ino, Size: e.size, Dir: e.dirIno}
		key := func(p string) at { return at{e.share, p} }
		if op == guestspec.WatchModify {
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
		switch e.action {
		case actionRenamedOld:
			if i+1 < len(evs) && !used[i+1] && evs[i+1].action == actionRenamedNew && evs[i+1].share == e.share {
				used[i+1] = true
				add(&evs[i+1], guestspec.WatchRename, e)
				continue
			}
			add(e, guestspec.WatchRemove, nil)
		case actionRemoved:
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
