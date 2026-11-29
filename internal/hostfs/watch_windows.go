//go:build windows

package hostfs

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// The watcher tells the guest of changes made on the host to its shares, so
// that it may replay them; see fuse.Replayer. Windows tells it of the
// guest's own changes too, which hostfs made: those it must not replay, or a
// watcher in the guest that writes to what it watches would see each of its
// writes twice, and one that acts on its writes would never stop. So hostfs
// notes what it changes while a watcher runs: the files it is writing to or
// last wrote to, and when, and the names it makes, removes or renames.

// ownOp is the guest's changes to one file or name.
type ownOp struct {
	inflight int       // changes begun and not yet done
	done     time.Time // when the last one was done
}

// nameWindow is how long after the guest changed a name the host's records
// of a change to it are taken as the guest's. A record comes within a few
// milliseconds of the change; a change the host makes to the name within
// this time goes unreplayed.
const nameWindow = 2 * time.Second

// ownForget is how long ownership is kept after the guest's last change.
const ownForget = 30 * time.Second

type owned struct {
	mu    sync.Mutex
	files map[fileID]*ownOp
	names map[string]*ownOp // lower-cased host paths
}

// mine notes that the guest is about to change the files keys and the names
// paths, until the function it returns is called, which may name files the
// change made. It does nothing unless a watcher runs.
func (fs *FS) mine(paths []path, keys ...fileID) func(made ...fileID) {
	if !fs.watching.Load() {
		return func(...fileID) {}
	}
	o := &fs.own
	o.mu.Lock()
	for _, k := range keys {
		opOf(o.files, k).inflight++
	}
	for _, p := range paths {
		opOf(o.names, strings.ToLower(string(p))).inflight++
	}
	o.mu.Unlock()
	return func(made ...fileID) {
		now := time.Now()
		o.mu.Lock()
		defer o.mu.Unlock()
		for _, k := range keys {
			op := o.files[k]
			op.inflight--
			op.done = now
		}
		for _, k := range made {
			opOf(o.files, k).done = now
		}
		for _, p := range paths {
			op := o.names[strings.ToLower(string(p))]
			op.inflight--
			op.done = now
		}
	}
}

func opOf[K comparable](m map[K]*ownOp, k K) *ownOp {
	op := m[k]
	if op == nil {
		op = &ownOp{}
		m[k] = op
	}
	return op
}

// ownFile reports whether a change to the file key whose change time is
// changed, in FILETIME units, is the guest's.
func (fs *FS) ownFile(key fileID, changed int64) bool {
	o := &fs.own
	o.mu.Lock()
	defer o.mu.Unlock()
	op := o.files[key]
	return op != nil && (op.inflight > 0 || changed <= filetime(op.done))
}

// ownName reports whether a record of a change to the name p, seen at
// seen, is of the guest's.
func (fs *FS) ownName(p string, seen time.Time) bool {
	o := &fs.own
	o.mu.Lock()
	defer o.mu.Unlock()
	op := o.names[strings.ToLower(p)]
	return op != nil && (op.inflight > 0 || seen.Sub(op.done) < nameWindow)
}

// forgetOwn drops what the guest changed long enough ago.
func (fs *FS) forgetOwn(now time.Time) {
	o := &fs.own
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, op := range o.files {
		if op.inflight == 0 && now.Sub(op.done) > ownForget {
			delete(o.files, k)
		}
	}
	for k, op := range o.names {
		if op.inflight == 0 && now.Sub(op.done) > ownForget {
			delete(o.names, k)
		}
	}
}

// Watching.

var procReadDirectoryChangesEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReadDirectoryChangesExW")

const (
	notifyFilter = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE | windows.FILE_NOTIFY_CHANGE_ATTRIBUTES
	notifyExtendedInformation = 2 // READ_DIRECTORY_NOTIFY_INFORMATION_CLASS
	notifyBuffer              = 512 << 10
	notifyBufferRemote        = 64 << 10 // the most a network share takes
	watchBatch                = 20 * time.Millisecond
	watchPendingMax           = 1 << 17
)

// WatchStats counts what a watcher saw.
type WatchStats struct {
	Changes, Own, Overflows, Dropped int
}

type watcher struct {
	fs   *FS
	emit func([]guestspec.WatchChange)

	mu      sync.Mutex
	pending []hostEvent
	wake    chan struct{}
	stats   WatchStats
}

// Watch tells emit of the changes the host makes to the shares, other than
// the guest's own, a batch at a time, until ctx is done; emit may take as
// long as it likes, while changes made meanwhile wait for the next batch.
// It returns once every share's watch has ended.
func (fs *FS) Watch(ctx context.Context, emit func([]guestspec.WatchChange)) WatchStats {
	fs.watching.Store(true)
	w := &watcher{fs: fs, emit: emit, wake: make(chan struct{}, 1)}
	var wg sync.WaitGroup
	for i, sh := range fs.shares {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := w.watchShare(ctx, i, sh); err != nil && ctx.Err() == nil {
				fs.logf("watching %s: %v", sh.Path, err)
			}
		}()
	}
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		w.flush(ctx)
	}()
	wg.Wait()
	<-flushed
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stats
}

func (w *watcher) watchShare(ctx context.Context, index int, sh *share) error {
	dir, only := sh.win, ""
	if sh.File {
		dir, only = filepath.Dir(sh.win), filepath.Base(sh.win)
	}
	name, err := windows.UTF16PtrFromString(dir)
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

	root := ntPath(dir)
	ext := procReadDirectoryChangesEx.Find() == nil
	buf := make([]byte, notifyBuffer)
	for ctx.Err() == nil {
		ov := windows.Overlapped{HEvent: ev}
		err := w.read(h, buf, &ov, !sh.File, ext)
		if ext && errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
			ext = false // ReFS gives no extended information
			continue
		}
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) && len(buf) > notifyBufferRemote {
			buf = buf[:notifyBufferRemote] // a network share
			continue
		}
		if err != nil {
			return err
		}
		var n uint32
		if err := windows.GetOverlappedResult(h, &ov, &n, true); err != nil {
			if errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
				return nil
			}
			return err
		}
		seen := time.Now()
		if n == 0 {
			w.mu.Lock()
			if w.stats.Overflows == 0 {
				w.fs.logf("watching %s: more changes at once than Windows keeps; some are lost", sh.Path)
			}
			w.stats.Overflows++
			w.mu.Unlock()
			continue
		}
		evs, err := decodeNotify(buf[:n], ext)
		if err != nil {
			w.fs.logf("watching %s: %v", sh.Path, err)
		}
		var got []hostEvent
		for i := range evs {
			if e, ok := w.classify(index, sh, root, only, &evs[i], seen); ok {
				got = append(got, e)
			}
		}
		w.add(got)
	}
	return nil
}

func (w *watcher) read(h windows.Handle, buf []byte, ov *windows.Overlapped, subtree, ext bool) error {
	if !ext {
		return windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), subtree, notifyFilter, nil, ov, 0)
	}
	var sub uintptr
	if subtree {
		sub = 1
	}
	r, _, err := procReadDirectoryChangesEx.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), sub,
		notifyFilter, 0, uintptr(unsafe.Pointer(ov)), 0, notifyExtendedInformation)
	if r == 0 {
		return err
	}
	return nil
}

// classify turns a record into an event to replay, unless it is of the
// guest's own change, or of nothing the guest would see change: a file
// share's directory's other files, or a directory's modification time.
func (w *watcher) classify(index int, sh *share, root path, only string, n *notifyEvent, seen time.Time) (hostEvent, bool) {
	e := hostEvent{share: index, action: n.action}
	full := root.child(n.name)
	if only != "" {
		if !strings.EqualFold(n.name, only) {
			return e, false
		}
		if n.action == actionRemoved || n.action == actionRenamedOld {
			return e, false // the share is gone; nothing in the guest to tell
		}
		e.action = actionModified // replaced or written: the file's content changed
	} else {
		parts := strings.Split(n.name, `\`)
		for i, p := range parts {
			parts[i] = guestName(p)
		}
		e.path = strings.Join(parts, "/")
		e.dir = string(full[:strings.LastIndexByte(string(full), '\\')])
	}
	own := func() bool {
		w.mu.Lock()
		w.stats.Own++
		w.mu.Unlock()
		return false
	}
	if n.ext {
		e.size = n.size
		e.mode = typeOf(n.attrs, n.tag)
		if validID(n.id) {
			var k fileID
			le.PutUint64(k[:], n.id)
			e.ino, e.id = k.ino(), n.id
		}
		if validID(n.dirID) && only == "" {
			var k fileID
			le.PutUint64(k[:], n.dirID)
			e.dirIno = k.ino()
		}
	}
	var st fileStat
	statted := false
	stat := func() bool {
		if !statted {
			var err error
			st, err = statPath(full)
			if err != nil {
				return false
			}
			statted = true
			e.size, e.mode, e.ino = st.size, w.fs.attr(&st).Mode&fuse.ModeType, st.key.ino()
		}
		return true
	}
	switch e.action {
	case actionModified:
		if n.ext && n.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
			return e, false
		}
		var key fileID
		changed := n.changed
		if n.ext && validID(n.id) && only == "" {
			le.PutUint64(key[:], n.id)
		} else {
			if !stat() {
				return e, false // gone already: a record of its removal follows
			}
			key, changed = st.key, st.changed
		}
		if e.mode == fuse.ModeDir {
			return e, false
		}
		if w.fs.ownFile(key, changed) {
			return e, own()
		}
	default:
		if w.fs.ownName(string(full), seen) {
			return e, own()
		}
		if (e.action == actionAdded || e.action == actionRenamedNew) && (!n.ext || e.ino == 0) {
			stat()
		}
	}
	return e, true
}

// typeOf is the type of a file with Windows attributes attrs and reparse
// tag tag, as fs.attr gives it.
func typeOf(attrs, tag uint32) uint32 {
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		switch tag {
		case tagSymlink, tagMountPoint, tagLxSymlink:
			return fuse.ModeLink
		case tagAfUnix:
			return fuse.ModeSocket
		case tagLxFIFO:
			return fuse.ModeFIFO
		case tagLxChr:
			return fuse.ModeChar
		case tagLxBlk:
			return fuse.ModeBlock
		}
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fuse.ModeDir
	}
	return fuse.ModeFile
}

func (w *watcher) add(evs []hostEvent) {
	if len(evs) == 0 {
		return
	}
	w.mu.Lock()
	room := watchPendingMax - len(w.pending)
	if len(evs) > room {
		w.stats.Dropped += len(evs) - max(room, 0)
		evs = evs[:max(room, 0)]
	}
	w.pending = append(w.pending, evs...)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// flush hands what the shares' watches saw to emit, every watchBatch at
// most, until ctx is done.
func (w *watcher) flush(ctx context.Context) {
	tick := time.NewTicker(ownForget)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			w.fs.forgetOwn(now)
			continue
		case <-w.wake:
		}
		// Let the rest of what was done at once come in.
		select {
		case <-ctx.Done():
			return
		case <-time.After(watchBatch):
		}
		w.mu.Lock()
		evs := w.pending
		w.pending = nil
		w.mu.Unlock()
		inos := map[string]uint64{}
		changes := assemble(evs, w.fs.Writeback, func(e *hostEvent) uint64 {
			if ino, ok := inos[e.dir]; ok {
				return ino
			}
			var ino uint64
			if e.dir != "" {
				if st, err := statPath(path(e.dir)); err == nil {
					ino = st.key.ino()
				}
			}
			inos[e.dir] = ino
			return ino
		})
		if len(changes) == 0 {
			continue
		}
		w.mu.Lock()
		w.stats.Changes += len(changes)
		w.mu.Unlock()
		w.emit(changes)
	}
}
