//go:build windows

package volume

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckDriverOptions: Docker's local driver's options are checked as
// Docker checks them at create, in its words.
func TestCheckDriverOptions(t *testing.T) {
	for _, c := range []struct {
		opts map[string]string
		want string // "" for none
	}{
		{nil, ""},
		{map[string]string{"type": "none", "o": "bind", "device": `C:\x`}, ""},
		{map[string]string{"type": "none"}, ""}, // Docker takes it, and fails at mount
		{map[string]string{"type": "tmpfs", "device": "tmpfs", "o": "size=10m"}, ""},
		{map[string]string{"type": "tmpfs"}, `missing required option: "device"`},
		{map[string]string{"o": "bind", "device": `C:\x`}, `missing required option: "type"`},
		{map[string]string{"foo": "1"}, `invalid option: "foo"`},
		{map[string]string{"type": "none", "size": "1g"}, "quota size requested but no quota support"},
		{map[string]string{"type": "ufs"}, ""},
		{map[string]string{"type": "ufs", "device": `C:\x`}, `invalid option: "device": a volume of type ufs is a disk`},
		{map[string]string{"type": "nfs", "o": "addr=1.2.3.4"}, "type=nfs is not supported"},
	} {
		err := CheckDriverOptions(c.opts)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%v: %v, want %q", c.opts, err, c.want)
		}
	}
}

// TestBindSource: the folder of a bind-backed volume, checked as Docker
// checks it at mount.
func TestBindSource(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	os.WriteFile(file, nil, 0o644)
	for _, c := range []struct {
		opts map[string]string
		want string // "" for none
		ro   bool
	}{
		{map[string]string{"type": "none", "o": "bind", "device": dir}, "", false},
		{map[string]string{"type": "none", "o": "rbind,ro", "device": dir}, "", true},
		{map[string]string{"type": "none", "o": "bind", "device": `.\rel`}, `mount .\rel: no such file or directory`, false},
		{map[string]string{"type": "none", "o": "bind", "device": filepath.Join(dir, "nosuch")}, "no such file or directory", false},
		{map[string]string{"type": "none", "o": "bind", "device": file}, "not a directory", false},
		{map[string]string{"type": "none", "device": dir}, "only o=bind", false},
		{map[string]string{"type": "none", "o": "bind,nfsvers=4", "device": dir}, "option nfsvers=4 is not supported", false},
	} {
		path, ro, err := BindSource("v", c.opts)
		switch {
		case c.want == "" && (err != nil || path != dir || ro != c.ro):
			t.Errorf("%v: %q %v %v", c.opts, path, ro, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "error while mounting volume 'v': failed to mount local volume: ")):
			t.Errorf("%v: %v, want %q", c.opts, err, c.want)
		}
	}
}

// TestBindVolume: a bind-backed volume has no disk, takes nothing of the
// host's disk, is in use by no server, and its removal leaves its folder.
func TestBindVolume(t *testing.T) {
	s := Open(testRoot(t))
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "kept"), []byte("x"), 0o644)
	opts := map[string]string{"type": "none", "o": "bind", "device": dir}
	v, err := s.CreateOpts("bound", Options{Size: 1 << 30, Shared: true, Driver: opts})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v.Disk()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a bind-backed volume has a disk: %v", err)
	}
	got, err := s.Get("bound")
	if err != nil || got.Kind() != KindBind || got.Size != 0 || got.Shared || got.Options["device"] != dir || got.Mountpoint() != dir {
		t.Fatalf("Get: %+v, %v", got, err)
	}
	if n, err := got.OnDisk(); n != 0 || err != nil {
		t.Errorf("OnDisk: %d, %v", n, err)
	}
	if busy, err := got.InUse(); busy || err != nil {
		t.Errorf("InUse: %v, %v", busy, err)
	}
	if changed, err := s.SetShared("bound"); changed || err != nil {
		t.Errorf("SetShared: %v, %v", changed, err)
	}
	// Ensure leaves an existing volume's options as they are.
	if again, made, err := s.EnsureOpts("bound", Options{Size: 1 << 30}); made || err != nil || again.Kind() != KindBind {
		t.Errorf("EnsureOpts: %+v, %v, %v", again, made, err)
	}
	if err := s.Remove("bound"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "kept")); err != nil || string(data) != "x" {
		t.Errorf("the folder lost its file: %q, %v", data, err)
	}
	if _, err := s.CreateOpts("bad", Options{Driver: map[string]string{"foo": "1"}}); err == nil || err.Error() != `create bad: invalid option: "foo"` {
		t.Errorf("bad option: %v", err)
	}
}
