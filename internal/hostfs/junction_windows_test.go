//go:build windows

package hostfs

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
)

// swapped is a share in which a junction out of it has taken the place of
// a directory the guest knows.
type swapped struct {
	fs                       *FS
	dir, outside             string
	share, d, sub, f, victim fuse.Entry
	before                   map[string]string // what is outside
}

// swapIn makes a share with a directory d, which the guest looks up with
// what is in it, and moves the junction in d's place, as the host, another
// container or the guest itself may: a node keeps its name, and a path
// built with it now leads through the junction.
func swapIn(t *testing.T) *swapped {
	s := &swapped{dir: testDir(t), outside: testDir(t)}
	for _, base := range []string{filepath.Join(s.dir, "d"), s.outside} {
		write(t, filepath.Join(base, "f"), "inside")
		write(t, filepath.Join(base, "sub", "g"), "inside")
	}
	write(t, filepath.Join(s.outside, "f"), "secret")
	write(t, filepath.Join(s.outside, "only"), "secret")
	write(t, filepath.Join(s.dir, "victim"), "mine")
	os.Mkdir(filepath.Join(s.outside, "empty"), 0o755)
	junction(t, filepath.Join(s.dir, "j"), s.outside)
	s.fs = newFS(t, Share{Path: s.dir})
	s.share, s.d = walk(t, s.fs, "0"), walk(t, s.fs, "0/d")
	s.sub, s.f, s.victim = walk(t, s.fs, "0/d/sub"), walk(t, s.fs, "0/d/f"), walk(t, s.fs, "0/victim")
	s.before = tree(t, s.outside)
	for _, r := range [][2]string{{"d", "was"}, {"j", "d"}} {
		if err := os.Rename(filepath.Join(s.dir, r[0]), filepath.Join(s.dir, r[1])); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// tree reads every file under dir.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if info.IsDir() {
			m[rel] = "directory"
			return nil
		}
		b, err := os.ReadFile(p)
		m[rel] = info.Mode().String() + " " + info.ModTime().String() + " " + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestJunctionSwapped does each operation by the nodes of a directory whose
// place a junction out of the share has taken: each must fail, and nothing
// outside may be read or changed.
func TestJunctionSwapped(t *testing.T) {
	const mode = 0o644
	ops := map[string]func(s *swapped) error{
		"lookup":  func(s *swapped) error { _, err := s.fs.Lookup(ctx, s.d.Node, "only"); return err },
		"getattr": func(s *swapped) error { _, err := s.fs.Getattr(ctx, s.f.Node); return err },
		"open to read": func(s *swapped) error {
			fh, err := s.fs.Open(ctx, s.f.Node, fuse.ORdonly)
			if err == nil {
				s.fs.Release(s.f.Node, fh)
			}
			return err
		},
		"open to write": func(s *swapped) error {
			fh, err := s.fs.Open(ctx, s.f.Node, fuse.OWronly)
			if err == nil {
				s.fs.Write(ctx, s.f.Node, fh, 0, []byte("pwned"))
				s.fs.Release(s.f.Node, fh)
			}
			return err
		},
		"opendir below": func(s *swapped) error {
			fh, err := s.fs.Opendir(ctx, s.sub.Node)
			if err == nil {
				err = s.fs.Readdir(ctx, s.sub.Node, fh, 0, false, func(fuse.DirEntry) bool { return true })
				s.fs.Releasedir(s.sub.Node, fh)
			}
			return err
		},
		"create": func(s *swapped) error {
			e, fh, err := s.fs.Create(ctx, s.d.Node, "new", fuse.OWronly|fuse.OCreat, mode)
			if err == nil {
				s.fs.Release(e.Node, fh)
			}
			return err
		},
		"mkdir":   func(s *swapped) error { _, err := s.fs.Mkdir(ctx, s.d.Node, "new", 0o755); return err },
		"mknod":   func(s *swapped) error { _, err := s.fs.Mknod(ctx, s.d.Node, "new", fuse.ModeFile|mode, 0); return err },
		"symlink": func(s *swapped) error { _, err := s.fs.Symlink(ctx, s.d.Node, "new", "x"); return err },
		"setattr": func(s *swapped) error {
			_, err := s.fs.Setattr(ctx, s.f.Node, fuse.SetattrIn{Valid: fuse.SetSize, Size: 1})
			return err
		},
		"unlink":      func(s *swapped) error { return s.fs.Unlink(ctx, s.d.Node, "only") },
		"rmdir":       func(s *swapped) error { return s.fs.Rmdir(ctx, s.d.Node, "empty") },
		"rename out":  func(s *swapped) error { return s.fs.Rename(ctx, s.d.Node, "only", s.share.Node, "stolen", 0) },
		"rename in":   func(s *swapped) error { return s.fs.Rename(ctx, s.share.Node, "victim", s.d.Node, "new", 0) },
		"rename over": func(s *swapped) error { return s.fs.Rename(ctx, s.share.Node, "victim", s.d.Node, "f", 0) },
		"link in":     func(s *swapped) error { _, err := s.fs.Link(ctx, s.victim.Node, s.d.Node, "new"); return err },
		"link out":    func(s *swapped) error { _, err := s.fs.Link(ctx, s.f.Node, s.share.Node, "stolen"); return err },
	}
	for _, byName := range []bool{false, true} {
		volumesByName = byName
		defer func() { volumesByName = false }()
		for name, op := range ops {
			t.Run(fmt.Sprintf("%s/volume by name %v", name, byName), func(t *testing.T) { through(t, op) })
		}
	}
}

// through does op in a share swapIn made.
func through(t *testing.T, op func(s *swapped) error) {
	s := swapIn(t)
	err := op(s)
	s.fs.Close()
	if err == nil {
		t.Error("went through the junction")
	} else {
		t.Log(err)
	}
	after := tree(t, s.outside)
	for f := range s.before {
		if after[f] != s.before[f] {
			t.Errorf("outside, %s was %q and is %q", f, s.before[f], after[f])
		}
	}
	for f := range after {
		if _, ok := s.before[f]; !ok {
			t.Errorf("outside, %s was made", f)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.dir, "stolen")); err == nil {
		t.Errorf("the share has %q from outside", b)
	}
}

// cloudRoot makes dir a sync root, as OneDrive's folder is one, for the
// test, or skips it. What toCloud then converts in it are placeholders:
// reparse points, directories too, with their data there.
func cloudRoot(t *testing.T, dir string) (toCloud func(p string)) {
	t.Helper()
	cld := windows.NewLazySystemDLL("cldapi.dll")
	if err := cld.Load(); err != nil {
		t.Skip(err)
	}
	ptr := func(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }
	id := []byte("runwhp test")
	reg := struct {
		size              uint32
		provider, version *uint16
		rootID            *byte
		rootIDLen         uint32
		fileID            *byte
		fileIDLen         uint32
		guid              windows.GUID
	}{provider: ptr("runwhp test"), version: ptr("1"), rootID: &id[0], rootIDLen: uint32(len(id)), fileID: &id[0], fileIDLen: uint32(len(id)),
		guid: windows.GUID{Data1: 0x5d1a7b59, Data2: 0x59, Data3: 0x4959, Data4: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}}
	reg.size = uint32(unsafe.Sizeof(reg))
	policies := struct {
		size                                               uint32
		hydration, hydrationMod, population, populationMod uint16
		inSync, hardLink, management                       uint32
	}{hydration: 2, population: 3} // full, always full
	policies.size = uint32(unsafe.Sizeof(policies))
	if r, _, _ := cld.NewProc("CfRegisterSyncRoot").Call(uintptr(unsafe.Pointer(ptr(dir))), uintptr(unsafe.Pointer(&reg)), uintptr(unsafe.Pointer(&policies)), 0); r != 0 {
		t.Skipf("no sync root here: %#x", r)
	}
	t.Cleanup(func() {
		if r, _, _ := cld.NewProc("CfUnregisterSyncRoot").Call(uintptr(unsafe.Pointer(ptr(dir)))); r != 0 {
			t.Errorf("CfUnregisterSyncRoot: %#x", r)
		}
	})
	return func(p string) {
		t.Helper()
		h, err := windows.CreateFile(ptr(p), windows.FILE_WRITE_DATA|windows.FILE_READ_ATTRIBUTES, 7, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		if r, _, _ := cld.NewProc("CfConvertToPlaceholder").Call(uintptr(h), uintptr(unsafe.Pointer(&id[0])), uintptr(len(id)), 1, 0, 0); r != 0 {
			t.Fatalf("CfConvertToPlaceholder %s: %#x", p, r)
		}
	}
}

// TestCloudFolder reads, writes, renames and links in a folder of cloud
// files, whose directories are reparse points, though not links.
func TestCloudFolder(t *testing.T) {
	dir := testDir(t)
	write(t, filepath.Join(dir, "d", "e", "f"), "cloud")
	toCloud := cloudRoot(t, dir)
	for _, p := range []string{`d`, `d\e`, `d\e\f`} {
		toCloud(filepath.Join(dir, p))
	}
	fs := newFS(t, Share{Path: dir})
	f := walk(t, fs, "0/d/e/f")
	e := walk(t, fs, "0/d/e")
	if st, err := statPath(ntPath(filepath.Join(dir, `d\e\f`))); err != nil {
		t.Errorf("stat: %v", err)
	} else {
		t.Logf("attributes %#x, tag %#x", st.attrs, st.tag)
	}
	if got := readAll(t, fs, f.Node); got != "cloud" {
		t.Errorf("read %q", got)
	}
	if _, err := fs.Mkdir(ctx, e.Node, "new", 0o755); err != nil {
		t.Errorf("mkdir: %v", err)
	}
	if err := fs.Rename(ctx, e.Node, "f", walk(t, fs, "0/d").Node, "g", 0); err != nil {
		t.Errorf("rename: %v", err)
	}
	if got := readAll(t, fs, walk(t, fs, "0/d/g").Node); got != "cloud" {
		t.Errorf("read %q once renamed", got)
	}
	if n := len(listDir(t, fs, e.Node, true)); n != 3 {
		t.Errorf("%d entries, want 3", n)
	}
}

// TestVolumeByName has shares, a directory's and a file's, on a volume named
// by its GUID.
func TestVolumeByName(t *testing.T) {
	volumesByName = true
	defer func() { volumesByName = false }()
	dir := testDir(t)
	write(t, filepath.Join(dir, "d", "f"), "data")
	fs := newFS(t, Share{Path: dir}, Share{Path: filepath.Join(dir, "d", "f"), File: true})
	if fs.shares[0].root.onDrive() {
		t.Fatalf("the root is %s", fs.shares[0].root)
	}
	if got := readAll(t, fs, walk(t, fs, "1").Node); got != "data" {
		t.Errorf("read %q through a file's share", got)
	}
	d := walk(t, fs, "0/d")
	if err := fs.Rename(ctx, d.Node, "f", walk(t, fs, "0").Node, "g", 0); err != nil {
		t.Errorf("rename: %v", err)
	}
	if got := readAll(t, fs, walk(t, fs, "0/g").Node); got != "data" {
		t.Errorf("read %q", got)
	}
}
