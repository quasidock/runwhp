//go:build windows

package compose

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"golang.org/x/sys/windows"
)

// TestMoveOCIEntryHeld checks that a pulled artifact moves into the cache
// though something holds one of its new files for a moment, as Windows'
// antivirus does, which makes Windows refuse to rename the directory.
func TestMoveOCIEntryHeld(t *testing.T) {
	cache := t.TempDir()
	tmp := filepath.Join(cache, ociTempPrefix+"held")
	manifest := []byte(`{"schemaVersion":2}`)
	file := filepath.Join(tmp, ociEntryManifestDir, ociEntryManifestFile)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	// Open as a scanner opens it, without FILE_SHARE_DELETE.
	p, _ := windows.UTF16PtrFromString(file)
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(cache, "entry")
	if err := os.Rename(tmp, local); err == nil {
		windows.CloseHandle(h)
		t.Skip("this file system renames a directory holding a file open without FILE_SHARE_DELETE")
	}
	time.AfterFunc(200*time.Millisecond, func() { windows.CloseHandle(h) })
	if err := moveOCIEntry(cache, tmp, local, digest.FromBytes(manifest)); err != nil {
		t.Fatal(err)
	}
	if !ociEntryMatches(local, digest.FromBytes(manifest)) {
		t.Errorf("the entry is not in place")
	}
}
