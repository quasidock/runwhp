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
// What the replayer writes, as FreeBSD's does for watchers to see a write,
// the server takes without giving it to the file system. FreeBSD's kernel may
// have other processes read and write through what the replayer opened: the
// file system then opens the file.
//
// Other requests of the replayer's are served as anyone's.
//
// An intent holds until the request that completes its change, or the next
// intent; the zero Intent drops it.
type Replayer interface {
	Intend(c Context, in Intent) error
}

// ReplayClaimer is implemented by replayers that want to know when the
// guest's replayer claims its role: from then on, the guest replays the
// changes made elsewhere it is told of.
type ReplayClaimer interface {
	Claimed()
}

// IntentOp is what an Intent's change does to names.
type IntentOp string

const (
	IntentCreate IntentOp = "create"
	IntentRemove IntentOp = "remove"
	IntentRename IntentOp = "rename"
	// IntentModify names a file written to, which may since have been
	// renamed or removed: shown, if so, as the node the guest knew.
	IntentModify IntentOp = "modify"
)

// Intent is a change the replayer is about to replay: a name made, removed
// or renamed. Paths are relative to the file system's root, with "/"
// between their elements.
type Intent struct {
	Op   IntentOp
	Mode uint32 // the file's type, as ModeType's bits
	Path string // the name made or removed, or the rename's new name
	Old  string // the rename's old name
	// Inos and OldInos, when the file system that made the change knows
	// them, are the inode numbers each element of Path and Old had when
	// the change was made, so that a directory removed since may be shown
	// as the node the guest knew.
	Inos, OldInos []uint64
}

// Encode returns in as ReplayXattr's value: its fields with NULs between,
// and last the inode numbers, in hexadecimal, after "i=" and "o=".
func (in Intent) Encode() []byte {
	parts := []string{string(in.Op), strconv.FormatUint(uint64(in.Mode), 8), in.Path}
	if in.Op == IntentRename {
		parts = append(parts, in.Old)
	}
	if len(in.Inos) > 0 {
		parts = append(parts, "i="+hexList(in.Inos))
	}
	if len(in.OldInos) > 0 {
		parts = append(parts, "o="+hexList(in.OldInos))
	}
	return []byte(strings.Join(parts, "\x00"))
}

func hexList(ns []uint64) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.FormatUint(n, 16)
	}
	return strings.Join(s, ",")
}

func parseHexList(s string) ([]uint64, bool) {
	var out []uint64
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.ParseUint(f, 16, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// ParseIntent decodes ReplayXattr's value.
func ParseIntent(b []byte) (Intent, bool) {
	parts := strings.Split(string(b), "\x00")
	var inos, oldInos []uint64
	for len(parts) > 3 {
		last := parts[len(parts)-1]
		var list *[]uint64
		switch {
		case strings.HasPrefix(last, "i="):
			list = &inos
		case strings.HasPrefix(last, "o="):
			list = &oldInos
		}
		if list == nil {
			break
		}
		ns, ok := parseHexList(last[2:])
		if !ok || *list != nil {
			return Intent{}, false
		}
		*list = ns
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 3 {
		return Intent{}, false
	}
	mode, err := strconv.ParseUint(parts[1], 8, 32)
	if err != nil || uint32(mode)&^ModeType != 0 || parts[2] == "" {
		return Intent{}, false
	}
	in := Intent{Op: IntentOp(parts[0]), Mode: uint32(mode), Path: parts[2], Inos: inos, OldInos: oldInos}
	switch {
	case in.Op == IntentRename && len(parts) == 4 && parts[3] != "":
		in.Old = parts[3]
	case (in.Op == IntentCreate || in.Op == IntentRemove || in.Op == IntentModify) && len(parts) == 3:
	default:
		return Intent{}, false
	}
	return in, true
}

// ReplayClaimBreaker is ReplayXattr's value with which a thread claims a
// breaker's role: it recalls what its guest caches of a change made
// elsewhere, as the server asks, and its requests carry Context.Break. A
// guest may have any number, so that one waiting on a lock in its kernel
// holds up no other. Being one gives no power over what others see.
const ReplayClaimBreaker = "claim-breaker"

// BreakerClaimer is implemented by file systems that recall what a guest
// caches through its breakers: BreakerClaimed is called as one claims its
// role, after which the file system may grant the guest leases.
type BreakerClaimer interface {
	BreakerClaimed()
}

// KeepCacher is implemented by file systems that say, file by file, whether
// a guest opening a file may keep its pages cached from before.
type KeepCacher interface {
	KeepCache(c Context, node uint64) bool
}

// DirCacher is implemented by file systems that say, as a guest opens a
// directory, whether its kernel may cache the listing it reads, and
// whether it may list from the one it cached before.
type DirCacher interface {
	CacheDir(c Context, node uint64) (cache, keep bool)
}

func (s *Server) isBreaker(pid uint32) bool {
	s.brMu.Lock()
	defer s.brMu.Unlock()
	return s.breakers[pid]
}

// replayXattr handles a SETXATTR of ReplayXattr on the root.
func (s *Server) replayXattr(c Context, value []byte) error {
	if string(value) == ReplayClaimBreaker {
		bc, ok := s.FS.(BreakerClaimer)
		if !ok {
			return EOPNOTSUPP
		}
		s.brMu.Lock()
		if s.breakers == nil {
			s.breakers = map[uint32]bool{}
		}
		s.breakers[c.PID] = true
		s.brMu.Unlock()
		s.breaking.Store(true)
		bc.BreakerClaimed()
		return nil
	}
	r, ok := s.FS.(Replayer)
	if !ok {
		return EOPNOTSUPP
	}
	if string(value) == ReplayClaim {
		if s.replayer.CompareAndSwap(0, c.PID) {
			if rc, ok := r.(ReplayClaimer); ok {
				rc.Claimed()
			}
			return nil
		}
		if s.replayer.Load() == c.PID {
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

// ENOENTUncached is ENOENT for a name the guest is not to remember as
// missing: one in a directory changing elsewhere, as the host's are, whose
// replayed changes the guest's memory of it would stop.
var ENOENTUncached error = errUncachedENOENT

var errUncachedENOENT = uncachedErrno{ENOENT}

type uncachedErrno struct{ Errno }

func (u uncachedErrno) Unwrap() error { return u.Errno }
