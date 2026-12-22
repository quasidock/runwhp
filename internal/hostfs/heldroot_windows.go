//go:build windows

package hostfs

import (
	"errors"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// The object manager finds network paths, \??\UNC\server\share, and
// volumes by name, \??\Volume{GUID}, through links of its own, which
// OBJ_DONT_REPARSE refuses like any other; only drive letters it does not.
// So the files of a share not on a drive are opened relative to a handle
// of its root, by a name with no such link in it.

// onDrive reports whether p starts with a drive letter, \??\C:.
func (p path) onDrive() bool {
	return len(p) >= 6 && p[:4] == `\??\` && p[5] == ':'
}

// heldRoot is the root of a share not on a drive: the directory shared, or
// the one a shared file is in.
type heldRoot struct {
	p path

	// mu is held, shared, while h is used, and taken to change it.
	mu sync.RWMutex
	h  windows.Handle // 0 once closed
}

// heldRoots are those of the shares open now.
var heldRoots struct {
	sync.RWMutex
	all []*heldRoot
}

// holdRoot opens p, a path GetFinalPathNameByHandle gave, for what is
// under it to be opened by.
func holdRoot(p path) (*heldRoot, error) {
	r := &heldRoot{p: p}
	if err := r.reopen(); err != nil {
		return nil, err
	}
	heldRoots.Lock()
	heldRoots.all = append(heldRoots.all, r)
	heldRoots.Unlock()
	return r, nil
}

// reopen opens the root, again after its connection was lost. It follows
// links on the way, as when the user named the share, and so checks that
// it came to where the share is.
func (r *heldRoot) reopen() error {
	h, _, err := ntCreate(0, string(r.p), windows.OBJ_CASE_INSENSITIVE, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE, 0, nil)
	if err != nil {
		return err
	}
	form := uint32(0)
	if strings.HasPrefix(string(r.p), `\??\Volume{`) {
		form = volumeNameGUID
	}
	if win, err := finalPath(h, form); err != nil || !strings.EqualFold(string(ntPath(win)), string(r.p)) {
		closeHandle(h)
		return windows.STATUS_REPARSE_POINT_ENCOUNTERED
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.h != 0 {
		closeHandle(r.h)
	}
	r.h = h
	return nil
}

func (r *heldRoot) close() {
	if r == nil {
		return
	}
	heldRoots.Lock()
	for i, o := range heldRoots.all {
		if o == r {
			heldRoots.all = append(heldRoots.all[:i:i], heldRoots.all[i+1:]...)
			break
		}
	}
	heldRoots.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.h != 0 {
		closeHandle(r.h)
		r.h = 0
	}
}

// under finds the root p is under, and p's name from there, or refuses a
// path that is in no share.
func under(p path) (*heldRoot, string, error) {
	heldRoots.RLock()
	defer heldRoots.RUnlock()
	for _, r := range heldRoots.all {
		if len(p) < len(r.p) || !strings.EqualFold(string(p[:len(r.p)]), string(r.p)) {
			continue
		}
		rest := string(p[len(r.p):])
		if rest == "" || rest[0] == '\\' || strings.HasSuffix(string(r.p), `\`) {
			return r, strings.TrimPrefix(rest, `\`), nil
		}
	}
	return nil, "", windows.STATUS_REPARSE_POINT_ENCOUNTERED
}

// atHeld calls f with the root of p and p's name from there, and once more
// if the root's connection was lost.
func atHeld(p path, f func(root windows.Handle, name string) error) error {
	r, name, err := under(p)
	if err != nil {
		return err
	}
	call := func() error {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return f(r.h, name)
	}
	if err = call(); disconnected(err) && r.reopen() == nil {
		err = call()
	}
	return err
}

// disconnected reports whether err says a handle's connection was lost.
func disconnected(err error) bool {
	for _, s := range []windows.NTStatus{windows.STATUS_NETWORK_NAME_DELETED, windows.STATUS_CONNECTION_DISCONNECTED, windows.STATUS_CONNECTION_RESET,
		windows.STATUS_FILE_CLOSED, windows.STATUS_VIRTUAL_CIRCUIT_CLOSED, windows.STATUS_VOLUME_DISMOUNTED} {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}
