package fuse

import (
	"strconv"
	"strings"
)

// A guest learns of changes made elsewhere, on the host or by other guests,
// only when it asks: the kernel's virtio-fs has no queue on which a file
// system could tell it. So a watcher in the guest, inotify's, sees nothing
// of them. To let it, a process in the guest, the replayer, makes each such
// change again through the guest's own file system, so that the kernel raises
// the events it raises for any change; the file system recognizes the
// replayer's requests and answers them as if it had made the change, which
// is already made, without making it.
//
// The replayer claims the role by setting ReplayXattr on the root to
// "claim", before any other process of the guest can: the server then counts
// its process id, as requests carry it, as the replayer's until the guest
// mounts the file system again. Before a change that adds, removes or renames
// a name, the replayer sets ReplayXattr to the change's Intent, so that the
// file system knows which names to show as they were before the change.
const ReplayXattr = "trusted.runwhp.replay"

// ReplayXattr's values that claim the replayer's role, and that drop an
// intent a change the replayer could not replay left behind.
const (
	ReplayClaim = "claim"
	ReplayClear = "clear"
)

// Replayer is implemented by file systems that answer a replayer's requests.
// The server sets Context.Replay on them, and passes Intend each intent the
// replayer gives. The file system must then:
//
//   - answer a LOOKUP of the intent's new name with ENOENT, and one of its
//     old name, or of the name it removes, with a node, real or not;
//   - answer MKNOD, MKDIR, SYMLINK and CREATE of the new name with the file
//     now there, or a node of the intent's type if it is gone again;
//   - answer UNLINK, RMDIR and RENAME of the intent's names with success,
//     changing nothing but its own idea of where its nodes are;
//   - open files for the replayer without opening them, and answer SETATTR
//     with the file's attributes as they are, setting nothing.
//
// Other requests of the replayer's are served as anyone's.
//
// An intent holds until the request that completes its change, or the next
// intent; the zero Intent drops it.
type Replayer interface {
	Intend(c Context, in Intent) error
}

// IntentOp is what an Intent's change does to names.
type IntentOp string

const (
	IntentCreate IntentOp = "create"
	IntentRemove IntentOp = "remove"
	IntentRename IntentOp = "rename"
)

// Intent is a change the replayer is about to replay: a name made, removed
// or renamed. Paths are relative to the file system's root, with "/"
// between their elements.
type Intent struct {
	Op   IntentOp
	Mode uint32 // the file's type, as ModeType's bits
	Path string // the name made or removed, or the rename's new name
	Old  string // the rename's old name
}

// Encode returns in as ReplayXattr's value.
func (in Intent) Encode() []byte {
	parts := []string{string(in.Op), strconv.FormatUint(uint64(in.Mode), 8), in.Path}
	if in.Op == IntentRename {
		parts = append(parts, in.Old)
	}
	return []byte(strings.Join(parts, "\x00"))
}

// ParseIntent decodes ReplayXattr's value.
func ParseIntent(b []byte) (Intent, bool) {
	parts := strings.Split(string(b), "\x00")
	if len(parts) < 3 {
		return Intent{}, false
	}
	mode, err := strconv.ParseUint(parts[1], 8, 32)
	if err != nil || uint32(mode)&^ModeType != 0 || parts[2] == "" {
		return Intent{}, false
	}
	in := Intent{Op: IntentOp(parts[0]), Mode: uint32(mode), Path: parts[2]}
	switch {
	case in.Op == IntentRename && len(parts) == 4 && parts[3] != "":
		in.Old = parts[3]
	case (in.Op == IntentCreate || in.Op == IntentRemove) && len(parts) == 3:
	default:
		return Intent{}, false
	}
	return in, true
}

// replayXattr handles a SETXATTR of ReplayXattr on the root.
func (s *Server) replayXattr(c Context, value []byte) error {
	r, ok := s.FS.(Replayer)
	if !ok {
		return EOPNOTSUPP
	}
	if string(value) == ReplayClaim {
		if s.replayer.CompareAndSwap(0, c.PID) || s.replayer.Load() == c.PID {
			return nil
		}
		return EPERM
	}
	if !c.Replay {
		return EPERM
	}
	if string(value) == ReplayClear {
		return r.Intend(c, Intent{})
	}
	in, ok := ParseIntent(value)
	if !ok {
		return EINVAL
	}
	return r.Intend(c, in)
}
