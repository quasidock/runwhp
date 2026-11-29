package guestspec

// WatchPort is the vsock port on which init takes the changes made to the
// container's files from elsewhere: on the host, to its bind mounts, and by
// other containers, to the shared volumes it mounts. Init replays each
// through the guest's own file system, so that inotify's watchers in the
// container see it as they would a change made there; see fuse.ReplayXattr.
//
// Init listens on it when Spec.Watch is set, from before the container's
// process starts. The host connects once, and sends a WatchBatch as a JSON
// line whenever it has changes; init answers each with a WatchAck line once
// it has replayed what it would. The host sends the next batch only then.
const WatchPort = 1030

// What a WatchChange did.
const (
	WatchCreate = "create" // a file, directory or link made at Path
	WatchRemove = "remove" // the file at Path removed
	WatchModify = "modify" // the file at Path written to, or its attributes changed
	WatchRename = "rename" // the file at Old renamed to Path
)

// WatchChange is one change made elsewhere to a file the container sees.
type WatchChange struct {
	Op string `json:"op"`
	// Where the file is: share Share of the bind mounts, or of the
	// delegated ones with Delegated set, or the shared volume Spec.Mounts
	// mounts at index Volume, when Volume is set. Path, and Old, are
	// relative to its root, with "/" between their elements, in the
	// guest's names; "" is a file share's file.
	Share     int    `json:"share,omitempty"`
	Delegated bool   `json:"delegated,omitempty"`
	Volume    *int   `json:"volume,omitempty"`
	Path      string `json:"path"`
	Old       string `json:"old,omitempty"`
	// Mode is the file's type, as st_mode's S_IFMT bits, or 0 if the host
	// no longer knows it, as for a file removed.
	Mode uint32 `json:"mode,omitempty"`
	// Ino and Dir are the inode numbers of the file and of the directory
	// it is in, as the guest sees them, or 0 if unknown: init replays only
	// changes something in the guest watches.
	Ino uint64 `json:"ino,omitempty"`
	Dir uint64 `json:"dir,omitempty"`
	// OldDir is the inode number of the directory a rename's Old was in.
	OldDir uint64 `json:"oldDir,omitempty"`
	// Inos and OldInos are the inode numbers of Path's and Old's elements
	// when the change was made, where the server knows them, as a shared
	// volume's does: see fuse.Intent.
	Inos    []uint64 `json:"inos,omitempty"`
	OldInos []uint64 `json:"oldInos,omitempty"`
	Size    int64    `json:"size,omitempty"`
}

// WatchBatch is changes in the order they were made.
type WatchBatch struct {
	Seq     uint64        `json:"seq"`
	Changes []WatchChange `json:"changes"`
}

// WatchAck answers a WatchBatch: how many of its changes init replayed, and
// how many it skipped, as nothing watched them or their replay failed.
type WatchAck struct {
	Seq      uint64 `json:"seq"`
	Replayed int    `json:"replayed"`
	Skipped  int    `json:"skipped"`
	// Errors are why some of the changes skipped could not be replayed, a
	// few of them at most.
	Errors []string `json:"errors,omitempty"`
}
