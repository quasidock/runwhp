//go:build windows

package hostfs

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// TestHeldRoots finds the share a network path is in, and opens its root
// again once its connection is lost. No server is needed: what is opened
// is a local directory.
func TestHeldRoots(t *testing.T) {
	a, b := &heldRoot{p: `\??\UNC\srv\share\a`}, &heldRoot{p: `\??\UNC\srv\share\ab`}
	heldRoots.Lock()
	old := heldRoots.all
	heldRoots.all = []*heldRoot{a, b}
	heldRoots.Unlock()
	defer func() {
		heldRoots.Lock()
		heldRoots.all = old
		heldRoots.Unlock()
	}()
	for _, c := range []struct {
		p    path
		root *heldRoot
		name string
	}{
		{`\??\UNC\srv\share\a`, a, ""},
		{`\??\UNC\srv\share\a\x\y`, a, `x\y`},
		{`\??\UNC\SRV\Share\AB\x`, b, "x"},
		{`\??\UNC\srv\share\abc`, nil, ""},
		{`\??\UNC\srv\share`, nil, ""},
	} {
		if r, name, err := under(c.p); r != c.root || name != c.name || (err == nil) != (c.root != nil) {
			t.Errorf("under(%s) = %v, %q, %v", c.p, r, name, err)
		}
		if c.p.onDrive() {
			t.Errorf("%s is on a drive", c.p)
		}
	}
	if !path(`\??\C:\UNC\x`).onDrive() || path(`\??\Volume{1}\x`).onDrive() {
		t.Error("a drive's path is not told from a volume's")
	}

	dir := testDir(t)
	write(t, filepath.Join(dir, "f"), "x")
	r := &heldRoot{p: ntPath(finalOf(t, dir))}
	if err := r.reopen(); err != nil {
		t.Fatal(err)
	}
	defer r.close()
	heldRoots.Lock()
	heldRoots.all = append(heldRoots.all, r)
	heldRoots.Unlock()
	calls := 0
	first := r.h
	err := atHeld(r.p.child("f"), func(root windows.Handle, name string) error {
		if calls++; calls == 1 {
			return windows.STATUS_NETWORK_NAME_DELETED
		}
		h, _, err := ntCreate(root, name, pathAttrs, statAccess, windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT, 0, nil)
		if err == nil {
			closeHandle(h)
		}
		return err
	})
	if err != nil || calls != 2 {
		t.Errorf("after a lost connection (handle %#x, then %#x): %v, %d calls", first, r.h, err, calls)
	}
}

// finalOf is dir's path as a share's root has it.
func finalOf(t *testing.T, dir string) string {
	t.Helper()
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(dir), windows.FILE_READ_ATTRIBUTES, 7, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	win, err := finalPath(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	return win
}
