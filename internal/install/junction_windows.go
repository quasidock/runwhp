//go:build windows

package install

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// A junction is a directory with a reparse point that names another. Unlike
// a symbolic link, any user can make one, and setting the reparse point of
// one there is leads it elsewhere in a single step.

const maxReparse = 16 << 10 // MAXIMUM_REPARSE_DATA_BUFFER_SIZE

// setJunction makes the directory link lead to target, an absolute path on
// a local drive, whether or not link is a junction already.
func setJunction(link, target string) error {
	if !filepath.IsAbs(target) || strings.HasPrefix(target, `\\`) {
		return fmt.Errorf("a junction cannot lead to %s: it takes a folder on a local drive", target)
	}
	if err := os.Mkdir(link, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	target = filepath.Clean(target)
	subst, print := utf16.Encode([]rune(`\??\`+target)), utf16.Encode([]rune(target))
	path := append(append(append([]uint16{}, subst...), 0), append(print, 0)...)
	// REPARSE_DATA_BUFFER, of a mount point.
	b := make([]byte, 16, 16+2*len(path))
	binary.LittleEndian.PutUint32(b[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(b[4:], uint16(8+2*len(path)))
	binary.LittleEndian.PutUint16(b[10:], uint16(2*len(subst)))
	binary.LittleEndian.PutUint16(b[12:], uint16(2*len(subst)+2))
	binary.LittleEndian.PutUint16(b[14:], uint16(2*len(print)))
	for _, u := range path {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	h, err := openReparse(link, windows.GENERIC_WRITE)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &b[0], uint32(len(b)), nil, 0, &n, nil); err != nil {
		return &os.PathError{Op: "make a junction of", Path: link, Err: err}
	}
	return nil
}

// junctionTarget is where the junction link leads.
func junctionTarget(link string) (string, error) {
	h, err := openReparse(link, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	b := make([]byte, maxReparse)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &b[0], uint32(len(b)), &n, nil); err != nil {
		return "", &os.PathError{Op: "read the junction", Path: link, Err: err}
	}
	b = b[:n]
	if len(b) < 16 || binary.LittleEndian.Uint32(b) != windows.IO_REPARSE_TAG_MOUNT_POINT {
		return "", &os.PathError{Op: "read the junction", Path: link, Err: errors.New("it is another kind of link")}
	}
	off, size := int(binary.LittleEndian.Uint16(b[8:])), int(binary.LittleEndian.Uint16(b[10:]))
	if 16+off+size > len(b) {
		return "", &os.PathError{Op: "read the junction", Path: link, Err: errors.New("it is damaged")}
	}
	u := make([]uint16, size/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[16+off+2*i:])
	}
	return strings.TrimPrefix(string(utf16.Decode(u)), `\??\`), nil
}

// openReparse opens the directory at path itself, not what it leads to.
func openReparse(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}
