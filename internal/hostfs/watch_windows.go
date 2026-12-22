//go:build windows

package hostfs

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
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
	// contents are the files written to, by the lower-cased host path they
	// were opened at: where a file's id does not fit in 64 bits, a stat by
	// name, the only one a watcher may make, gives none.
	contents map[string]*ownOp
	// changing holds when the host last changed each directory, by its
	// lower-cased host path: see FS.changing.
	changing map[string]time.Time
}

// mineFile notes that the guest is about to change the content or
// attributes of the file key, opened at p, until the function it returns
// is called. It does nothing unless a watcher runs.
func (fs *FS) mineFile(key fileID, p string) func() {
	if !fs.watching.Load() {
		return func() {}
	}
	o := &fs.own
	o.mu.Lock()
	f, c := opOf(o.files, key), opOf(o.contents, p)
	f.inflight++
	c.inflight++
	o.mu.Unlock()
	return func() {
		now := time.Now()
		o.mu.Lock()
		f.inflight--
		c.inflight--
		f.done, c.done = now, now
		o.mu.Unlock()
	}
}

// ownPath reports whether a change to the file at host path p whose change
// time is changed is the guest's, by the path the guest opened it at.
func (fs *FS) ownPath(p string, changed int64) bool {
	o := &fs.own
	o.mu.Lock()
	defer o.mu.Unlock()
	op := o.contents[strings.ToLower(p)]
	return op != nil && (op.inflight > 0 || changed <= filetime(op.done))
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
	for _, m := range []map[string]*ownOp{o.names, o.contents} {
		for k, op := range m {
			if op.inflight == 0 && now.Sub(op.done) > ownForget {
				delete(m, k)
			}
		}
	}
	for k, at := range o.changing {
		if now.Sub(at) > changingFor {
			delete(o.changing, k)
		}
	}
}

// knownInos returns the inode numbers of the files the guest knows, by
// their lower-cased host paths. Only these can be watched: a watch needs a
// lookup first.
func (fs *FS) knownInos() map[string]uint64 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	out := make(map[string]uint64, len(fs.nodes))
	for _, n := range fs.nodes {
		if n == fs.root || n.key == (fileID{}) {
			continue
		}
		out[strings.ToLower(string(fs.pathLocked(n)))] = n.key.ino()
	}
	return out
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
	// dirs are directories reported modified a moment ago, by lower-cased
	// host path, to look at again: see recheck.
	dirs map[string]dirCheck
}

type dirCheck struct {
	e     hostEvent
	seen  time.Time // when the record came
	until time.Time
}

// dirRecheck is how often, and dirRecheckFor how long, a directory
// reported modified is looked at again.
const (
	dirRecheck    = 250 * time.Millisecond
	dirRecheckFor = 2 * time.Second
)

// Watch tells emit of the changes the host makes to the shares, other than
// the guest's own, a batch at a time, until ctx is done; emit may take as
// long as it likes, while changes made meanwhile wait for the next batch.
// It returns once every share's watch has ended.
func (fs *FS) Watch(ctx context.Context, emit func([]guestspec.WatchChange)) WatchStats {
	fs.watching.Store(true)
	w := &watcher{fs: fs, emit: emit, wake: make(chan struct{}, 1), dirs: map[string]dirCheck{}}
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

// beforeWatchRead, set by tests, is called before each read of a share's
// changes.
var beforeWatchRead func()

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
	defer closeHandle(h)
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return err
	}
	defer closeHandle(ev)
	stop := context.AfterFunc(ctx, func() { windows.CancelIoEx(h, nil) })
	defer stop()

	root := ntPath(dir)
	ext := procReadDirectoryChangesEx.Find() == nil
	// Windows writes to both after read returns: neither may be on the
	// goroutine's stack, which moves as it grows.
	buf := make([]byte, notifyBuffer)
	var ov windows.Overlapped
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&buf[0])
	pin.Pin(&ov)
	// What runwhp knows of directories is good only while each share's
	// watch runs, from the first read on; see dircache_windows.go.
	up := false
	defer func() {
		w.fs.dirsOff.Store(true)
		w.fs.forgetDirs()
	}()
	for ctx.Err() == nil {
		if beforeWatchRead != nil {
			beforeWatchRead()
		}
		ov = windows.Overlapped{HEvent: ev}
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
		if ctx.Err() != nil {
			// stop's cancel may have come before the read did.
			windows.CancelIoEx(h, &ov)
		}
		if !up {
			up = true
			w.fs.dirsUp.Add(1)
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
			w.fs.forgetDirs()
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
			e, ok := w.classify(index, sh, root, only, &evs[i], seen)
			if ok {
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
	traceWatchRecord.Add(1)
	full := root.child(n.name)
	e := hostEvent{share: index, action: n.action, full: string(full)}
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
		w.fs.noteChanging(e.dir)
		w.fs.nameAppeared(&e)
	}
	own := func() bool {
		traceWatchOwn.Add(1)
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
	// Stats by name alone: see statName.
	var st fileStat
	statted, keyed := false, false
	var statErr error
	stat := func() bool {
		if !statted {
			var err error
			st, keyed, err = statName(full)
			if err != nil {
				statErr = err
				return false
			}

			statted = true
			e.size, e.mode = st.size, w.fs.attr(&st).Mode&fuse.ModeType
			if keyed {
				e.ino = st.key.ino()
			}
		}
		return true
	}
	switch e.action {
	case actionModified:
		if n.ext && n.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
			w.noteDir(e, only, seen)
			return e, false
		}
		var key fileID
		changed := n.changed
		if n.ext && validID(n.id) && only == "" {
			le.PutUint64(key[:], n.id)
			keyed = true
		} else {
			if !stat() {
				// Gone already: a record of its removal follows, but for a
				// directory on ReFS, which may record none. A directory the
				// guest knows is taken as removed, unless a record says
				// otherwise; see hostEvent.gone.
				if errors.Is(errno(statErr), fuse.ENOENT) && only == "" && w.fs.knownDir(string(full)) {
					if w.fs.ownName(string(full), seen) {
						return e, own() // the guest removed it
					}
					e.action, e.mode, e.gone = actionRemoved, fuse.ModeDir, true
					return e, true
				}
				return e, false
			}
			key, changed = st.key, st.changed
		}
		if e.mode == fuse.ModeDir {
			w.noteDir(e, only, seen)
			return e, false
		}
		if keyed && w.fs.ownFile(key, changed) || w.fs.ownPath(string(full), changed) {
			return e, own()
		}
	default:
		if e.action == actionRemoved || e.action == actionRenamedOld {
			w.mu.Lock()
			delete(w.dirs, strings.ToLower(e.full))
			w.mu.Unlock()
		}
		if w.fs.ownName(string(full), seen) {
			return e, own()
		}
		if (e.action == actionAdded || e.action == actionRenamedNew) && (!n.ext || e.ino == 0) {
			stat()
		}
	}
	return e, true
}

// noteDir notes a directory reported modified, by a record that came at
// seen, to look at again.
func (w *watcher) noteDir(e hostEvent, only string, seen time.Time) {
	if only != "" {
		return
	}
	w.mu.Lock()
	w.dirs[strings.ToLower(e.full)] = dirCheck{e: e, seen: seen, until: time.Now().Add(dirRecheckFor)}
	w.mu.Unlock()
}

// recheck looks again at the directories reported modified a moment ago:
// one that is gone, that the guest knew, and that no record told of the
// removal of, was removed while some program held it open, which ReFS
// records nothing of, even as the program lets it go. Unless the guest
// removed it itself, around when the record came.
func (w *watcher) recheck(now time.Time) {
	w.mu.Lock()
	var check []dirCheck
	for k, d := range w.dirs {
		if now.After(d.until) {
			delete(w.dirs, k)
			continue
		}
		check = append(check, d)
	}
	w.mu.Unlock()
	var gone []hostEvent
	for _, d := range check {
		_, _, err := statName(path(d.e.full))
		if err == nil || !errors.Is(errno(err), fuse.ENOENT) {
			continue
		}
		w.mu.Lock()
		_, still := w.dirs[strings.ToLower(d.e.full)]
		delete(w.dirs, strings.ToLower(d.e.full))
		w.mu.Unlock()
		if still && w.fs.knownDir(d.e.full) && !w.fs.ownName(d.e.full, d.seen) {
			e := d.e
			e.action, e.mode, e.gone, e.ino = actionRemoved, fuse.ModeDir, true, 0
			gone = append(gone, e)
		}
	}
	w.add(gone)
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
	for i := range evs {
		w.fs.hostChanged(&evs[i])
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
	dirs := time.NewTicker(dirRecheck)
	defer dirs.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			w.fs.forgetOwn(now)
			continue
		case now := <-dirs.C:
			w.recheck(now)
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
		// The inode numbers the guest knows: what it does not know, it
		// cannot watch. Nothing is stat'd here: see statName.
		known := w.fs.knownInos()
		for i := range evs {
			if evs[i].ino == 0 {
				evs[i].ino = known[strings.ToLower(evs[i].full)]
			}
		}
		changes := assemble(evs, w.fs.Writeback, func(e *hostEvent) uint64 {
			return known[strings.ToLower(e.dir)]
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

// knownDir reports whether the guest knows a directory at host path p.
func (fs *FS) knownDir(p string) bool {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, n := range fs.nodes {
		if n.dir && n != fs.root && strings.EqualFold(string(fs.pathLocked(n)), p) {
			return true
		}
	}
	return false
}

// changingFor is how long after the host changed a directory a name looked
// up in it and found missing is not remembered so by the guest: the guest
// may be about to replay its making, or its renaming, which a name it
// remembers as missing would stop.
const changingFor = 2 * time.Second

// noteChanging notes that the host has changed the directory dir.
func (fs *FS) noteChanging(dir string) {
	o := &fs.own
	o.mu.Lock()
	o.changing[strings.ToLower(dir)] = time.Now()
	o.mu.Unlock()
}

// changing reports whether the host changed the directory p is in a moment
// ago.
func (fs *FS) changing(p path) bool {
	if !fs.watching.Load() {
		return false
	}
	dir := strings.ToLower(string(p[:max(strings.LastIndexByte(string(p), '\\'), 0)]))
	o := &fs.own
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.changing[dir]
	return ok && time.Since(at) < changingFor
}
