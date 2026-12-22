//go:build windows

package container

import (
	"errors"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/storefile"
)

// Records are read and replaced while other runwhps may be reading them,
// as package storefile allows.

// readShared reads a whole file, letting others replace it meanwhile.
func readShared(path string) ([]byte, error) { return storefile.Read(path) }

// OpenShared opens a file for reading, letting others replace or delete it
// meanwhile, as `logs -f` must not keep a container from being removed.
func OpenShared(path string) (*os.File, error) { return storefile.Open(path) }

// logOpenWait is how long openLogFile waits out what holds a log file.
var logOpenWait = time.Second

// openLogFile is OpenShared for a file of a log. Another program, an
// antivirus scanner say, may hold a file just written so that nobody else
// can open it: openLogFile waits for it, as a log read without the file
// would lack its lines, and nothing would say so. A file being deleted,
// which Windows refuses to open as access denied, is fs.ErrNotExist.
func openLogFile(path string) (*os.File, error) {
	delay := 5 * time.Millisecond
	for deadline := time.Now().Add(logOpenWait); ; delay = min(2*delay, 100*time.Millisecond) {
		f, err := OpenShared(path)
		denied := errors.Is(err, windows.ERROR_ACCESS_DENIED)
		if err == nil || !denied && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return f, err
		}
		if time.Now().After(deadline) {
			if denied {
				err = &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
			}
			return nil, err
		}
		time.Sleep(delay)
	}
}

// writeAtomic replaces the file at path with data, so readers see the old
// contents or the new, never part of either.
func writeAtomic(path string, data []byte) error { return storefile.Replace(path, data) }

// createWith makes a new file holding data, failing with fs.ErrExist if
// there is one, as storefile.Create does.
func createWith(path string, data []byte) error { return storefile.Create(path, data) }
