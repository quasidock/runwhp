//go:build windows

package hostfs

import (
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
)

// pending is the owner, mode and times the guest gave a file it created and
// still holds open, not yet written to Windows. tar, cp -a and unpackers set
// each of them in a call of its own, which would each open the file, change
// one thing and close it: they are written instead in one go on the guest's
// handle, as it is closed, or before anything could see they were not.
//
// Until then the guest sees them as set, as attr lays them over what
// Windows says; Windows programs see the file as it was made, for as long
// as the guest holds it open.
type pending struct {
	mu sync.Mutex // held while it is written
	pendingState
}

type pendingState struct {
	h     *handle
	valid uint32 // fuse.SetUID, SetGID, SetMode and the time bits that are set
	uid   uint32
	gid   uint32
	mode  uint32 // type and permission bits
	atime int64  // FILETIME units
	mtime int64
	ctime int64
	attrs uint32 // the file's Windows attributes, for the read-only bit
}

// pendingBits are the changes a pending may hold.
const pendingBits = fuse.SetUID | fuse.SetGID | fuse.SetMode | fuse.SetAtime | fuse.SetMtime |
	fuse.SetAtimeNow | fuse.SetMtimeNow | fuse.SetCtime | fuse.SetHandle | fuse.SetKillSuidgid

// overlay lays pending changes to the file st describes over a.
func (fs *FS) overlay(st *fileStat, a *fuse.Attr) {
	if fs.npend.Load() == 0 {
		return
	}
	fs.pendMu.Lock()
	p := fs.pend[st.key]
	if p != nil {
		if p.valid&fuse.SetUID != 0 {
			a.UID = p.uid
		}
		if p.valid&fuse.SetGID != 0 {
			a.GID = p.gid
		}
		if p.valid&fuse.SetMode != 0 {
			a.Mode = a.Mode&fuse.ModeType | p.mode&0o7777
		}
		if p.atime != 0 {
			a.Atime = fromFiletime(p.atime)
		}
		if p.mtime != 0 {
			a.Mtime = fromFiletime(p.mtime)
		}
		if p.ctime > st.changed {
			a.Ctime = fromFiletime(p.ctime)
		}
	}
	fs.pendMu.Unlock()
}

// setPending records in on the file the guest created and holds open as
// node id, if it is one and in is only of what may wait, and returns its
// attributes after it. ok is false when in has to be made now.
func (fs *FS) setPending(id uint64, in fuse.SetattrIn) (a fuse.Attr, ok bool, err error) {
	if in.Valid&^pendingBits != 0 || in.Valid&(fuse.SetUID|fuse.SetGID|fuse.SetMode|fuse.SetKillSuidgid|
		fuse.SetAtime|fuse.SetMtime|fuse.SetAtimeNow|fuse.SetMtimeNow) == 0 {
		return a, false, nil
	}
	fs.mu.Lock()
	n := fs.nodes[id]
	var h *handle
	if n != nil {
		h = fs.fresh[n.key]
	}
	fs.mu.Unlock()
	if h == nil {
		return a, false, nil
	}
	var st fileStat
	if ok, err := h.use(func(wh windows.Handle) (err error) { st, err = statHandle(wh); return err }); !ok || err != nil {
		return a, false, nil
	}
	now := filetime(time.Now())
	cur := fs.attr(&st) // as the guest sees it, what is pending laid over
	fs.pendMu.Lock()
	p := fs.pend[st.key]
	if p == nil {
		p = &pending{pendingState: pendingState{h: h, mode: cur.Mode, uid: cur.UID, gid: cur.GID, attrs: st.attrs}}
		h.pend = p
		fs.pend[st.key] = p
		fs.npend.Add(1)
	}
	if in.Valid&fuse.SetUID != 0 {
		p.valid |= fuse.SetUID
		p.uid = in.UID
	}
	if in.Valid&fuse.SetGID != 0 {
		p.valid |= fuse.SetGID
		p.gid = in.GID
	}
	if in.Valid&fuse.SetMode != 0 {
		p.valid |= fuse.SetMode
		p.mode = p.mode&fuse.ModeType | in.Mode&0o7777
	}
	if in.Valid&fuse.SetKillSuidgid != 0 {
		if m := killSuidgid(p.mode); m != p.mode {
			p.valid |= fuse.SetMode
			p.mode = m
		}
	}
	switch {
	case in.Valid&fuse.SetAtimeNow != 0:
		p.atime = now
	case in.Valid&fuse.SetAtime != 0:
		p.atime = filetime(in.Atime)
	}
	switch {
	case in.Valid&fuse.SetMtimeNow != 0:
		p.mtime = now
	case in.Valid&fuse.SetMtime != 0:
		p.mtime = filetime(in.Mtime)
	}
	p.ctime = now
	fs.pendMu.Unlock()
	// A second open, which writes what is pending first, may have come
	// meanwhile: this change must not wait for the first handle's close.
	fs.mu.Lock()
	still := fs.fresh[st.key] == h
	fs.mu.Unlock()
	if !still {
		fs.settle(st.key)
	}
	return fs.attr(&st), true, nil
}

// pendNew records the owner and mode of a file just created without them,
// for h to write as it closes.
func (fs *FS) pendNew(st *fileStat, h *handle, uid, gid, mode uint32) {
	p := &pending{pendingState: pendingState{h: h, valid: fuse.SetUID | fuse.SetGID | fuse.SetMode,
		uid: uid, gid: gid, mode: mode, attrs: st.attrs}}
	fs.pendMu.Lock()
	h.pend = p
	fs.pend[st.key] = p
	fs.npend.Add(1)
	fs.pendMu.Unlock()
}

// killSuidgid clears the setuid bit of mode, and its setgid bit if it lets
// its group execute, as Linux does when a file is written, truncated or
// given away.
func killSuidgid(mode uint32) uint32 {
	mode &^= 0o4000
	if mode&0o010 != 0 {
		mode &^= 0o2000
	}
	return mode
}

// settle writes what is pending of the file key now, before something
// could see it was not.
func (fs *FS) settle(key fileID) {
	if fs.npend.Load() == 0 {
		return
	}
	fs.pendMu.Lock()
	p := fs.pend[key]
	fs.pendMu.Unlock()
	if p != nil {
		fs.apply(key, p)
	}
}

// apply writes p, pending of the file key, through its handle: the WSL
// metadata in one call, and the times and read-only attribute in another.
func (fs *FS) apply(key fileID, p *pending) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fs.pendMu.Lock()
	if fs.pend[key] != p {
		fs.pendMu.Unlock()
		return // written already
	}
	q := p.pendingState
	fs.pendMu.Unlock()
	end := fs.mineFile(key, q.h.lower)
	defer end()
	if q.h.share.eas && q.valid&(fuse.SetUID|fuse.SetGID|fuse.SetMode) != 0 {
		var eas []ea
		if q.valid&fuse.SetUID != 0 {
			eas = append(eas, eaU32("$LXUID", q.uid))
		}
		if q.valid&fuse.SetGID != 0 {
			eas = append(eas, eaU32("$LXGID", q.gid))
		}
		eas = append(eas, eaU32("$LXMOD", q.mode))
		if _, err := q.h.use(func(h windows.Handle) error { return setEA(h, eaBuffer(eas...)) }); err != nil {
			fs.logf("writing the owner and mode of a new file: %v", err)
		}
	}
	var attrs int64
	if q.valid&fuse.SetMode != 0 {
		// The owner's write bit is the read-only attribute too.
		a := q.attrs &^ windows.FILE_ATTRIBUTE_READONLY
		if q.mode&0o200 == 0 {
			a |= windows.FILE_ATTRIBUTE_READONLY
		}
		if a != q.attrs {
			if a == 0 {
				a = windows.FILE_ATTRIBUTE_NORMAL
			}
			attrs = int64(a)
		}
	}
	if q.atime != 0 || q.mtime != 0 || attrs != 0 {
		if _, err := q.h.use(func(h windows.Handle) error { return setBasic(h, q.atime, q.mtime, attrs) }); err != nil {
			fs.logf("writing the times of a new file: %v", err)
		}
	}
	fs.pendMu.Lock()
	if fs.pend[key] == p {
		delete(fs.pend, key)
		fs.npend.Add(-1)
	}
	q.h.pend = nil
	fs.pendMu.Unlock()
}

// GetattrHandle describes the file the guest holds open as fh, as fstat(2)
// asks, through the handle rather than by its name.
func (fs *FS) GetattrHandle(c fuse.Context, id, fh uint64) (fuse.Attr, error) {
	h, err := fs.openFile(fh)
	if err != nil || h.h == 0 {
		return fs.getattr(id)
	}
	var st fileStat
	if ok, err := h.use(func(wh windows.Handle) (err error) { st, err = statHandle(wh); return err }); !ok || err != nil {
		return fs.getattr(id)
	}
	return fs.attr(&st), nil
}

// SetattrKills says Setattr clears the setuid and setgid bits itself.
func (fs *FS) SetattrKills() {}

// KillSuidgid clears node id's setuid and setgid bits, as a write or a
// truncating open asks.
func (fs *FS) KillSuidgid(c fuse.Context, id, fh uint64) error {
	_, err := fs.Setattr(c, id, fuse.SetattrIn{Valid: fuse.SetKillSuidgid})
	return err
}
