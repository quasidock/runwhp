package dirwatch

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// bufferSize is how much of the changes Windows keeps for each watch
// between two reads; beyond it, the root is to be rescanned.
var bufferSize = 256 << 10

// afterRead, if set, is called after each read: tests slow the watch with
// it, so that changes pile up.
var afterRead func()

// beforeRead, if set, is called before each read.
var beforeRead func()

const (
	notifyFilter = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE | windows.FILE_NOTIFY_CHANGE_ATTRIBUTES
	notifyBufferRemote = 64 << 10 // the most a network share takes

	// ReadDirectoryChangesW's actions.
	actionAdded      = 1
	actionRemoved    = 2
	actionModified   = 3
	actionRenamedOld = 4
	actionRenamedNew = 5
)

// Watch tells emit of the changes made under roots, absolute paths each of
// a directory or a file, a batch at a time, once quiet has passed since the
// last change; emit may take as long as it likes, and changes made
// meanwhile wait for the next batch. A root that does not exist yet is
// watched from the nearest directory above it that does, and from itself
// once it is made. armed, if not nil, is called once each root is watched,
// or has failed its first watch: a change made after that is told of.
// Watch returns once ctx is done.
//
// A watched directory is held open, so Windows will not rename a directory
// above it while it is watched.
func Watch(ctx context.Context, roots []string, quiet time.Duration, armed func(), emit func([]Event)) {
	b := newBatcher(quiet, emit)
	var wg, arming sync.WaitGroup
	for _, r := range roots {
		wg.Add(1)
		arming.Add(1)
		go func() {
			defer wg.Done()
			watchRoot(ctx, filepath.Clean(r), sync.OnceFunc(arming.Done), b.add)
		}()
	}
	if armed != nil {
		go func() {
			arming.Wait()
			armed()
		}()
	}
	b.run(ctx)
	wg.Wait()
}

// target is what to watch for root: a directory, its subtree or not, and
// whether to keep only events under root, as when root is a file, or
// missing.
type target struct {
	dir     string
	subtree bool
	only    bool // keep only root's events, or those under it
	missing bool // root is not there: watch dir again once it is
}

func targetOf(root string) target {
	fi, err := os.Stat(root)
	switch {
	case err == nil && fi.IsDir():
		return target{dir: root, subtree: true}
	case err == nil:
		return target{dir: filepath.Dir(root), only: true}
	}
	dir := root
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return target{dir: dir, subtree: true, only: true, missing: true}
		}
		dir = parent
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return target{dir: dir, subtree: true, only: true, missing: true}
		}
	}
}

// watchRoot watches root until ctx is done, starting again whenever what
// it watches goes or root comes. It calls armed once its first watch is
// up, or has failed.
func watchRoot(ctx context.Context, root string, armed func(), add func([]Event)) {
	defer armed()
	backoff := 50 * time.Millisecond
	for ctx.Err() == nil {
		t := targetOf(root)
		started := time.Now()
		err := watchDir(ctx, root, t, armed, add)
		armed()
		if ctx.Err() != nil {
			return
		}
		if err != nil && !t.missing {
			// The directory watched went, or Windows failed it: what is
			// under root may have changed.
			if _, serr := os.Stat(root); serr != nil {
				add([]Event{{Path: root, Op: Removed}})
			} else {
				add([]Event{{Path: root, Op: Rescan}})
			}
		}
		if time.Since(started) > time.Second {
			backoff = 50 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, time.Second)
	}
}

// errRearm says root came, and is to be watched from itself.
var errRearm = errors.New("root made")

// watchDir watches t.dir for root until ctx is done, or an error, and
// calls armed once Windows has its first read of the directory's changes:
// what changes after that, it keeps until the next read.
func watchDir(ctx context.Context, root string, t target, armed func(), add func([]Event)) error {
	name, err := windows.UTF16PtrFromString(t.dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	stop := context.AfterFunc(ctx, func() { windows.CancelIoEx(h, nil) })
	defer stop()
	// Made between the look and the watch: to be watched from itself.
	if t.missing {
		if _, err := os.Stat(root); err == nil {
			add([]Event{{Path: root, Op: Changed}})
			return errRearm
		}
	}

	// Windows writes to both after ReadDirectoryChanges returns: neither may
	// be on the goroutine's stack, which moves as it grows.
	buf := make([]byte, bufferSize)
	var ov windows.Overlapped
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&buf[0])
	pin.Pin(&ov)
	for ctx.Err() == nil {
		if beforeRead != nil {
			beforeRead()
		}
		ov = windows.Overlapped{HEvent: ev}
		err := windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), t.subtree, notifyFilter, nil, &ov, 0)
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) && len(buf) > notifyBufferRemote {
			buf = buf[:notifyBufferRemote] // a network share
			continue
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			// stop's cancel may have come before the read did.
			windows.CancelIoEx(h, &ov)
		}
		armed()
		var n uint32
		if err := windows.GetOverlappedResult(h, &ov, &n, true); err != nil {
			if errors.Is(err, windows.ERROR_OPERATION_ABORTED) && ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) {
				add([]Event{{Path: root, Op: Rescan}})
				continue
			}
			return err
		}
		if n == 0 {
			add([]Event{{Path: root, Op: Rescan}})
			continue
		}
		recs, err := decode(buf[:n])
		var evs []Event
		rearm := false
		for _, r := range recs {
			p := filepath.Join(t.dir, r.name)
			if t.only && !under(p, root) {
				continue
			}
			op := Changed
			if r.action == actionRemoved || r.action == actionRenamedOld {
				op = Removed
			}
			evs = append(evs, Event{Path: p, Op: op})
			if t.missing && op == Changed {
				rearm = true
			}
		}
		if err != nil {
			// What could be read counts; the rest is lost.
			evs = append(evs, Event{Path: root, Op: Rescan})
		}
		add(evs)
		if afterRead != nil {
			afterRead()
		}
		if rearm {
			return errRearm
		}
	}
	return nil
}

// record is one FILE_NOTIFY_INFORMATION.
type record struct {
	action uint32
	name   string // relative to the directory watched, with "\" between elements
}

var errBadRecord = errors.New("malformed directory change record")

// decode decodes a buffer of FILE_NOTIFY_INFORMATION records.
func decode(b []byte) ([]record, error) {
	le := binary.LittleEndian
	const head = 12
	var recs []record
	for off := 0; off < len(b); {
		r := b[off:]
		if len(r) < head {
			return recs, errBadRecord
		}
		next := int(le.Uint32(r[0:]))
		nameLen := int(le.Uint32(r[8:]))
		if nameLen%2 != 0 || head+nameLen > len(r) || next != 0 && (next < head+nameLen || next > len(r) || next%4 != 0) {
			return recs, errBadRecord
		}
		u := make([]uint16, nameLen/2)
		for i := range u {
			u[i] = le.Uint16(r[head+2*i:])
		}
		recs = append(recs, record{action: le.Uint32(r[4:]), name: strings.TrimRight(string(utf16.Decode(u)), "\x00")})
		if next == 0 {
			break
		}
		off += next
	}
	return recs, nil
}
