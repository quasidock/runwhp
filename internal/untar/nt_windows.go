//go:build windows

package untar

import (
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The access a cached directory handle has: enough to open names in it.
const dirAccess = windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE | windows.SYNCHRONIZE

// openAt opens or creates name in the directory parent with NtCreateFile, as
// Go's os.Root does on Windows: case-insensitively, and failing with
// STATUS_REPARSE_POINT_ENCOUNTERED rather than following a reparse point.
func openAt(parent windows.Handle, name string, access, attrs, disposition, options uint32) (windows.Handle, error) {
	objName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return windows.InvalidHandle, err
	}
	oa := &windows.OBJECT_ATTRIBUTES{
		RootDirectory: parent,
		ObjectName:    objName,
		Attributes:    windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
	}
	oa.Length = uint32(unsafe.Sizeof(*oa))
	var h windows.Handle
	err = windows.NtCreateFile(&h, access|windows.SYNCHRONIZE, oa, &windows.IO_STATUS_BLOCK{}, nil, attrs,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, disposition,
		options|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_FOR_BACKUP_INTENT, 0, 0)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return h, nil
}

// openDir opens name in parent as a directory, creating it if it is missing,
// as go-archive's Mkdir does.
func openDir(parent windows.Handle, name string) (windows.Handle, error) {
	return openAt(parent, name, dirAccess, windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_OPEN_IF, windows.FILE_DIRECTORY_FILE)
}

// createFile creates name in parent, failing if it exists. It is read-only
// if the mode lacks the owner's write bit, as os.Root.OpenFile makes it.
func createFile(parent windows.Handle, name string, mode int64) (windows.Handle, error) {
	attrs := uint32(windows.FILE_ATTRIBUTE_NORMAL)
	if mode&0o200 == 0 {
		attrs = windows.FILE_ATTRIBUTE_READONLY
	}
	return openAt(parent, name, windows.FILE_GENERIC_WRITE, attrs, windows.FILE_CREATE,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SEQUENTIAL_ONLY|windows.FILE_OPEN_REPARSE_POINT)
}

// openRoot opens the directory dest, following a link at dest itself as
// os.OpenRoot does.
func openRoot(dest string) (windows.Handle, error) {
	abs, err := filepath.Abs(dest)
	if err != nil {
		return windows.InvalidHandle, err
	}
	switch {
	case strings.HasPrefix(abs, `\\?\`):
	case strings.HasPrefix(abs, `\\`):
		abs = `\\?\UNC\` + abs[2:]
	default:
		abs = `\\?\` + abs
	}
	p, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, dirAccess, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// filetime is t in FILETIME units, as windows.NsecToFiletime gives it.
func filetime(t time.Time) int64 {
	return t.UnixNano()/100 + 116444736000000000
}

// setTimes sets what go-archive's chtimes sets: creation and write times to
// mtime, access time to atime. The change time and attributes are kept.
func setTimes(h windows.Handle, atime, mtime int64) error {
	// FILE_BASIC_INFORMATION: creation, access, write and change times,
	// then attributes. Zero leaves a field as it is.
	b := [5]int64{mtime, atime, mtime, 0, 0}
	const fileBasicInformation = 4
	return windows.NtSetInformationFile(h, &windows.IO_STATUS_BLOCK{}, (*byte)(unsafe.Pointer(&b[0])), 40, fileBasicInformation)
}

// write writes all of b at the handle's position.
func write(h windows.Handle, b []byte) error {
	for len(b) > 0 {
		var n uint32
		chunk := b
		if len(chunk) > 1<<30 {
			chunk = chunk[:1<<30]
		}
		if err := windows.WriteFile(h, chunk, &n, nil); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// handleWriter writes to a handle, for io.CopyBuffer.
type handleWriter windows.Handle

func (w handleWriter) Write(b []byte) (int, error) {
	if err := write(windows.Handle(w), b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// chtimes is go-archive's chtimes: the parent is found through os.Root,
// which follows links inside the root, and the name itself is never
// followed.
func chtimes(root *os.Root, name string, atime, mtime int64) error {
	parent, err := root.OpenFile(filepath.Dir(name), os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer parent.Close()
	h, err := openAt(windows.Handle(parent.Fd()), filepath.Base(name), windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_OPEN, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return setTimes(h, atime, mtime)
}
