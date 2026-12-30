//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPurgeStore: a store goes only if it is one, and only once the user
// has said so.
func TestPurgeStore(t *testing.T) {
	there := func(dir string) bool { _, err := os.Stat(dir); return err == nil }
	mine := t.TempDir()
	for _, d := range []string{"photos", "imagesque"} {
		os.Mkdir(filepath.Join(mine, d), 0o755)
	}
	os.WriteFile(filepath.Join(mine, "images"), nil, 0o644) // a file, not the store's folder
	if err := purgeStore(mine, true, strings.NewReader("y\n")); err == nil || !there(filepath.Join(mine, "photos")) {
		t.Errorf("a folder of the user's: %v, there: %v", err, there(mine))
	}
	store := t.TempDir()
	os.MkdirAll(filepath.Join(store, "volumes", "db"), 0o755)
	for _, answer := range []string{"", "n\n", "\n", "yikes\n"} {
		if err := purgeStore(store, false, strings.NewReader(answer)); err != nil || !there(filepath.Join(store, "volumes", "db")) {
			t.Errorf("answered %q: %v, there: %v", answer, err, there(store))
		}
	}
	if err := purgeStore(store, false, strings.NewReader("y\n")); err != nil || there(store) {
		t.Errorf("agreed to: %v, there: %v", err, there(store))
	}
}

func TestWithin(t *testing.T) {
	for path, want := range map[string]bool{
		`C:\Programs\runwhp\current\runwhp.exe`: true,
		`c:\programs\RUNWHP\x`:                  true,
		`C:\Programs\runwhp2\runwhp.exe`:        false,
		`E:\Programs\runwhp\x`:                  false,
		`C:\Programs\x`:                         false,
	} {
		if got := within(path, `C:\Programs\runwhp`); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}
