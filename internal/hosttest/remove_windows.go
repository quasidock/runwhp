//go:build windows

// Package hosttest changes the host's files for tests that wait to be told
// of the change.
package hosttest

import (
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Remove removes a file once nothing else has it open, which a virus
// scanner may for a moment after it is written. ReFS never reports a
// removal made while another handle to the file is open: not then, nor
// once that handle closes.
func Remove(t testing.TB, path string) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		// Shared with nobody, the open fails while any other handle is there,
		// and none can come before the file goes, as this one closes.
		h, err := windows.CreateFile(name, windows.DELETE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
		if err == nil {
			err = windows.CloseHandle(h)
		}
		if err == nil {
			return
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || time.Now().After(deadline) {
			t.Fatalf("removing %s: %v", path, err)
		}
	}
}
