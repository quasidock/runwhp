//go:build windows

package hostfs

import (
	"errors"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fstrace"
	"github.com/quasidock/runwhp/internal/fuse"
)

// dataAccess is the access a file needs for open(2) flags.
func dataAccess(flags uint32) uint32 {
	access := uint32(statAccess)
	switch flags & fuse.OAccMode {
	case fuse.ORdonly:
		access |= windows.FILE_GENERIC_READ
	case fuse.OWronly:
		access |= windows.FILE_GENERIC_WRITE
	default:
		access |= windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE
	}
	return access
}

// openAccess is the access to open a file with for open(2) flags. With
// Writeback, a write-only open asks to read as well, since the guest reads
// the pages it writes in part; fallback is then the access to try should
// Windows refuse that, and 0 otherwise.
func (fs *FS) openAccess(flags uint32) (access, fallback uint32) {
	access = dataAccess(flags)
	if (fs.Writeback || fs.FreeBSD) && flags&fuse.OAccMode == fuse.OWronly {
		return dataAccess(flags&^fuse.OAccMode | fuse.ORdwr), access
	}
	return access, 0
}

func writes(flags uint32) bool {
	return flags&fuse.OAccMode != fuse.ORdonly || flags&fuse.OTrunc != 0
}

// openData opens a file for its data. Reparse points that are not links,
// such as cloud files, are opened through their file system filter, so their
// data is there; nothing else is ever followed.
func openData(p path, access uint32) (windows.Handle, error) {
	h, _, err := open(p, access, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, 0, nil)
	if err != nil {
		return 0, err
	}
	st, err := statHandle(h)
	if err != nil || st.attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return h, nil
	}
	if st.isLink() || st.tag == tagAfUnix || st.tag == tagLxFIFO || st.tag == tagLxChr || st.tag == tagLxBlk {
		closeHandle(h)
		return 0, fuse.EINVAL
	}
	closeHandle(h)
	h, _, err = createFile(p, access, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, 0, nil)
	return h, err
}

func truncate(h windows.Handle, size uint64) error {
	b := buffer(8)
	le.PutUint64(b, size)
	return setInfo(h, classEndOfFile, b)
}

// addHandle keeps h, open at p on sh, for the guest; fresh says the guest
// created the file and h may write its metadata.
func (fs *FS) addHandle(h windows.Handle, key fileID, p path, sh *share, write, fresh bool) (uint64, *handle) {
	lower := strings.ToLower(string(p))
	o := &handle{h: h, key: key, write: write, lower: lower, share: sh}
	if fs.watching.Load() {
		o.path = lower
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fh := fs.nextFH
	fs.nextFH++
	fs.handles[fh] = o
	fs.opens[key]++
	if fresh && fs.opens[key] == 1 {
		fs.fresh[key] = o
	} else {
		delete(fs.fresh, key)
	}
	return fh, o
}

// withFile calls f with the open file fh, whose Windows handle stays open
// until f returns.
func (fs *FS) withFile(fh uint64, f func(h *handle) error) error {
	for {
		h, err := fs.openFile(fh)
		if err != nil {
			return err
		}
		if ok, err := h.use(func(windows.Handle) error { return f(h) }); ok {
			return err
		}
		// Parked, and closed, since: it is opened anew.
	}
}

// parkAfter is how long a FreeBSD guest's handle for reading may go unread
// before it is parked.
const parkAfter = 100 * time.Millisecond

// park closes the Windows handle of a FreeBSD guest's open file fh, which
// is opened again should it be used, by openStandIn. Windows refuses to have
// a file that is open replaced by another, as many an editor saves one,
// whoever has it open: and a program that watches files with kqueue keeps
// each open, without ever reading it, and has the guest's kernel keep the
// handles of those that have read it. So a handle is parked as a program
// closes the file, and, with idle, one that was only opened, a while on.
func (fs *FS) park(fh uint64, idle bool) {
	fs.mu.Lock()
	h := fs.handles[fh]
	if h == nil || h.h == 0 || idle && (h.write || h.used.Load()) {
		fs.mu.Unlock()
		return
	}
	fs.handles[fh] = &handle{standIn: true, key: h.key, share: h.share}
	fs.closedLocked(h)
	fs.mu.Unlock()
	fs.closeLater(h)
}

// closedLocked counts h, which was open, as closed.
func (fs *FS) closedLocked(h *handle) {
	if fs.opens[h.key]--; fs.opens[h.key] <= 0 {
		delete(fs.opens, h.key)
	}
	if fs.fresh[h.key] == h {
		delete(fs.fresh, h.key)
	}
}

// openFile returns the open file fh.
func (fs *FS) openFile(fh uint64) (*handle, error) {
	fs.mu.Lock()
	h := fs.handles[fh]
	standIn := h != nil && h.h == 0 && h.standIn
	bad := h == nil || h.h == 0
	fs.mu.Unlock()
	switch {
	case standIn:
		return h, fs.openStandIn(fh, h)
	case bad:
		return nil, fuse.EBADF
	}
	return h, nil
}

// openStandIn opens h, a handle that was parked, or that the replayer has.
// FreeBSD's kernel keeps a handle for as long as the file is in use, and uses
// it for another process that has none of its own, as one that inherited the
// open file: the replayer's then reads and writes as any would.
func (fs *FS) openStandIn(fh uint64, h *handle) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	fs.mu.Lock()
	n := fs.byKey[nodeKey{h.share, h.key}]
	open, gone := h.h != 0, n == nil || fs.handles[fh] != h
	var p path
	if !gone {
		p = fs.pathLocked(n)
	}
	fs.mu.Unlock()
	if open {
		return nil // meanwhile
	}
	if gone {
		return fuse.ESTALE
	}
	modes := []uint32{fuse.ORdwr, fuse.ORdonly, fuse.OWronly}
	if h.share.ReadOnly {
		modes = modes[1:2]
	}
	var wh windows.Handle
	var err error
	for _, m := range modes {
		if wh, err = openData(p, dataAccess(m)); err == nil {
			h.write = writes(m)
			break
		}
	}
	if err != nil {
		return errno(err)
	}
	if st, err := statHandle(wh); err != nil || st.key != h.key {
		closeHandle(wh)
		return fuse.ESTALE // another file has its name now
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.handles[fh] != h {
		closeHandle(wh)
		return fuse.EBADF
	}
	h.h, h.lower = wh, strings.ToLower(string(p))
	if fs.watching.Load() {
		h.path = h.lower
	}
	fs.opens[h.key]++
	delete(fs.fresh, h.key)
	return nil
}

func (fs *FS) Open(c fuse.Context, id uint64, flags uint32) (uint64, error) {
	n, p, err := fs.getPath(id)
	if err != nil {
		return 0, err
	}
	if n == fs.root {
		return 0, fuse.EISDIR
	}
	if c.Replay {
		return fs.replayOpen(n), nil
	}
	if writes(flags) && n.share.ReadOnly {
		return 0, fuse.EROFS
	}
	// A second handle may change the file's metadata itself: what the
	// first has pending goes first.
	fs.mu.Lock()
	delete(fs.fresh, n.key)
	fs.mu.Unlock()
	fs.settle(n.key)
	access, fallback := fs.openAccess(flags)
	h, err := openData(p, access)
	if err != nil && fallback != 0 && errors.Is(errno(err), fuse.EACCES) {
		h, err = openData(p, fallback)
	}
	if err != nil {
		return 0, errno(err)
	}
	if flags&fuse.OTrunc != 0 {
		end := fs.mineFile(n.key, strings.ToLower(string(p)))
		err := truncate(h, 0)
		end()
		if err != nil {
			closeHandle(h)
			return 0, errno(err)
		}
	}
	fh, _ := fs.addHandle(h, n.key, p, n.share, writes(flags), false)
	if fs.FreeBSD && !writes(flags) {
		time.AfterFunc(parkAfter, func() { fs.park(fh, true) })
	}
	return fh, nil
}

func (fs *FS) Create(c fuse.Context, parent uint64, name string, flags, mode uint32) (fuse.Entry, uint64, error) {
	if c.Replay {
		e, err := fs.replayCreate(parent, name, fuse.ModeFile|mode&0o7777)
		if err != nil {
			return fuse.Entry{}, 0, err
		}
		n, err := fs.get(e.Node)
		if err != nil {
			return fuse.Entry{}, 0, err
		}
		return e, fs.replayOpen(n), nil
	}
	p, target, err := fs.child(parent, name, true)
	if err != nil {
		return fuse.Entry{}, 0, err
	}
	disposition := uint32(windows.FILE_OPEN_IF)
	if flags&fuse.OExcl != 0 {
		disposition = windows.FILE_CREATE
	}
	// A file made to be written gets its WSL metadata as it is closed,
	// with what the guest sets meanwhile, in one call rather than two: see
	// pending.
	lazy := p.share.eas && writes(flags)
	var ea []byte
	if p.share.eas && !lazy {
		ea = lxMetadata(c.UID, c.GID, fuse.ModeFile|mode&0o7777)
	}
	access, fallback := fs.openAccess(flags)
	end := fs.mine([]path{target})
	done := fs.adding(p, baseName(target))
	h, created, err := open(target, access, disposition, windows.FILE_NON_DIRECTORY_FILE, windows.FILE_ATTRIBUTE_NORMAL, ea)
	if err != nil && fallback != 0 && errors.Is(errno(err), fuse.EACCES) {
		h, created, err = open(target, fallback, disposition, windows.FILE_NON_DIRECTORY_FILE, windows.FILE_ATTRIBUTE_NORMAL, ea)
	}
	done(err == nil && created)
	if err != nil {
		end()
		err = errno(err)
		if errors.Is(err, fuse.EEXIST) {
			fs.mu.Lock()
			fs.staleLocked(p, baseName(target))
			fs.mu.Unlock()
		}
		return fuse.Entry{}, 0, err
	}
	if !created {
		fs.mu.Lock()
		fs.staleLocked(p, baseName(target))
		fs.mu.Unlock()
	}
	if !created && flags&fuse.OTrunc != 0 {
		if err := truncate(h, 0); err != nil {
			end()
			closeHandle(h)
			return fuse.Entry{}, 0, errno(err)
		}
	}
	st, err := statHandle(h)
	if err != nil {
		end()
		closeHandle(h)
		return fuse.Entry{}, 0, errno(err)
	}
	end(st.key)
	fh, o := fs.addHandle(h, st.key, target, p.share, true, created && writes(flags))
	if lazy && created {
		fs.pendNew(&st, o, c.UID, c.GID, fuse.ModeFile|mode&0o7777)
	}
	return fs.entry(p, baseName(target), &st), fh, nil
}

func (fs *FS) Read(c fuse.Context, id, fh uint64, off int64, buf []byte) (int, error) {
	defer traceRead.Since(fstrace.Start())
	n := 0
	err := fs.withFile(fh, func(h *handle) error {
		h.used.Store(true)
		for n < len(buf) {
			at := off + int64(n)
			ov := windows.Overlapped{Offset: uint32(at), OffsetHigh: uint32(at >> 32)}
			var done uint32
			err := windows.ReadFile(h.h, buf[n:], &done, &ov)
			n += int(done)
			if errors.Is(err, windows.ERROR_HANDLE_EOF) || (err == nil && done == 0) {
				break
			}
			if err != nil {
				return errno(err)
			}
		}
		return nil
	})
	return n, err
}

func (fs *FS) Write(c fuse.Context, id, fh uint64, off int64, data []byte) (int, error) {
	defer traceWrite.Since(fstrace.Start())
	n := 0
	err := fs.withFile(fh, func(h *handle) error {
		defer fs.mineFile(h.key, h.path)()
		for n < len(data) {
			at := off + int64(n)
			ov := windows.Overlapped{Offset: uint32(at), OffsetHigh: uint32(at >> 32)}
			var done uint32
			err := windows.WriteFile(h.h, data[n:], &done, &ov)
			n += int(done)
			if err != nil {
				return errno(err)
			}
			if done == 0 {
				return fuse.EIO
			}
		}
		return nil
	})
	return n, err
}

// Flush is a program's close of the file: others may still have it open.
func (fs *FS) Flush(c fuse.Context, id, fh uint64) error {
	if fs.FreeBSD {
		fs.park(fh, false)
	}
	return nil
}

func (fs *FS) Fsync(c fuse.Context, id, fh uint64, datasync bool) error {
	return fs.withFile(fh, func(h *handle) error {
		fs.settle(h.key)
		return errno(windows.FlushFileBuffers(h.h))
	})
}

func (fs *FS) Release(id, fh uint64) {
	fs.mu.Lock()
	h := fs.handles[fh]
	delete(fs.handles, fh)
	if h != nil && h.h != 0 {
		fs.closedLocked(h)
	}
	fs.mu.Unlock()
	if h != nil && h.h != 0 {
		fs.closeLater(h)
	}
}
