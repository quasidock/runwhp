//go:build windows

package volume

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/ufs"
)

// TestUFSVolume: a volume for FreeBSD containers is a disk of its size,
// without a file system until a guest makes one, and never a server's.
func TestUFSVolume(t *testing.T) {
	s := Open(testRoot(t))
	if _, err := s.CreateOpts("bsd", Options{Size: 2 << 30, Shared: true, Driver: map[string]string{"type": KindUFS}}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get("bsd")
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind() != KindUFS || !v.HasDisk() || v.Shared || v.Size != 2<<30 {
		t.Errorf("made %+v", v)
	}
	f, err := os.Open(v.Disk())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || fi.Size() != 2<<30 {
		t.Errorf("its disk: %v, %v", fi, err)
	}
	if _, err := ufs.Clean(f); !errors.Is(err, ufs.ErrNotUFS) {
		t.Errorf("a new volume's file system: %v", err)
	}
	if n, err := v.OnDisk(); err != nil || n > 1<<20 {
		t.Errorf("a new 2 GiB volume takes %d bytes (%v)", n, err)
	}

	ext, err := s.Create("ext", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if ext.Kind() == KindUFS || !ext.HasDisk() {
		t.Errorf("an ordinary volume is of kind %q", ext.Kind())
	}
	// Who cannot have it is told what to do.
	for _, err := range []error{ErrUFS(v), UFSInUse(v, "c")} {
		if s := err.Error(); !strings.Contains(s, "volume bsd is ") || !strings.Contains(s, "--opt shared=true") {
			t.Error(s)
		}
	}
	// Nor is one that was asked for ever made another kind.
	if v, did, err := s.ShareFresh("bsd"); did || err != nil || v.Kind() != KindUFS {
		t.Errorf("one made with type=ufs is shared: %+v, %v, %v", v, did, err)
	}
	if ok, err := s.Use("bsd"); !ok || err != nil {
		t.Errorf("using it: %v, %v", ok, err)
	}
}

// TestShareFresh: a volume that became FreeBSD's for the first container
// made with it becomes one for several as another is made, but not once a
// container has started with it, nor if a runwhp that kept no note of that
// made it.
func TestShareFresh(t *testing.T) {
	s := Open(testRoot(t))
	bsd := func(name string) *Volume {
		t.Helper()
		if _, err := s.Create(name, 1<<30); err != nil {
			t.Fatal(err)
		}
		v, err := s.ForFreeBSD(name)
		if err != nil || !v.UFS || !v.Fresh {
			t.Fatalf("%s: %+v, %v", name, v, err)
		}
		return v
	}
	was := bsd("fresh")
	// The container it was made for has its disk.
	f, err := disk.Open(was.Disk(), disk.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	v, did, err := s.ShareFresh("fresh")
	if err != nil || !did || v.Kind() != KindDisk || !v.Served || v.Disk() == was.Disk() {
		t.Fatalf("shared: %+v, %v, %v", v, did, err)
	}
	if again, err := s.Get("fresh"); err != nil || again.UFS || again.Fresh || !again.ThroughServer() {
		t.Errorf("as kept: %+v, %v", again, err)
	}
	if ok, err := s.Use("fresh"); ok || err != nil {
		t.Errorf("the first container starts with the disk it had: %v, %v", ok, err)
	}
	if v, err := s.ForFreeBSD("fresh"); err != nil || v.Kind() != KindDisk {
		t.Errorf("it is FreeBSD's again: %+v, %v", v, err)
	}

	bsd("used")
	if ok, err := s.Use("used"); !ok || err != nil {
		t.Errorf("using one: %v, %v", ok, err)
	}
	old := bsd("old")
	old.Fresh = false // as iteration 61's runwhp left it
	if err := old.write(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"used", "old"} {
		if v, did, err := s.ShareFresh(name); did || err != nil || v.Kind() != KindUFS {
			t.Errorf("%s: %+v, %v, %v", name, v, did, err)
		}
		if ok, err := s.Use(name); !ok || err != nil {
			t.Errorf("using %s: %v, %v", name, ok, err)
		}
	}
	if _, _, err := s.ShareFresh("none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no volume: %v", err)
	}
}

// TestForFreeBSD gives a FreeBSD container volumes made for nobody: one
// nothing has mounted becomes FreeBSD's, and one that was, however often,
// stays as it is.
func TestForFreeBSD(t *testing.T) {
	s := Open(testRoot(t))
	if _, err := s.CreateWith("new", 1<<30, map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	old, _ := s.Get("new")
	var wg sync.WaitGroup
	for range 4 { // at once, as compose makes its containers
		wg.Go(func() {
			if v, err := s.ForFreeBSD("new"); err != nil || v.Kind() != KindUFS || v.Labels["a"] != "b" || len(v.Options) != 0 {
				t.Errorf("a new volume: %+v, %v", v, err)
			}
		})
	}
	wg.Wait()
	v, err := s.Get("new")
	if err != nil || !v.UFS || v.Disk() == old.Disk() {
		t.Fatalf("%+v, %v", v, err)
	}
	if fi, err := os.Stat(v.Disk()); err != nil || fi.Size() != 1<<30 {
		t.Errorf("its disk: %v, %v", fi, err)
	}
	if _, err := os.Stat(old.Disk()); err == nil {
		t.Error("the disk it had is still there")
	}

	for name, at := range map[string]struct {
		off int64
		b   []byte
	}{
		"mounted": {0x2c, []byte{1, 2, 3, 4}}, // the time of its last mount
		"later":   {0x275, []byte{1}},         // the time's high byte, past 2106
		"counted": {0x34, []byte{1, 0}},
	} {
		v, err := s.Create(name, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(v.Disk(), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteAt(at.b, 1024+at.off)
		f.Close()
		if v, err := s.ForFreeBSD(name); err != nil || v.Kind() != KindDisk {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
		if _, err := os.Stat(v.Disk()); err != nil {
			t.Errorf("%s: its disk: %v", name, err)
		}
	}

	s.CreateOpts("shared", Options{Size: 1 << 30, Shared: true})
	s.CreateOpts("tmp", Options{Driver: map[string]string{"type": "tmpfs", "device": "tmpfs"}})
	for name, want := range map[string]string{"shared": KindDisk, "tmp": KindTmpfs} {
		if v, err := s.ForFreeBSD(name); err != nil || v.Kind() != want || !v.ThroughServer() {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
	}
	if _, err := s.ForFreeBSD("none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no volume: %v", err)
	}
	s.CreateOpts("folder", Options{Driver: map[string]string{"type": "none", "o": "bind", "device": t.TempDir()}})
	if v, err := s.ForFreeBSD("folder"); err != nil || v.Kind() != KindBind {
		t.Errorf("a host folder: %+v, %v", v, err)
	}
	// One a container has at the moment.
	held, _ := s.Create("held", 1<<30)
	f, err := disk.Open(held.Disk(), disk.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { f.Close() })
	if v, err := s.ForFreeBSD("held"); err != nil || v.Kind() != KindUFS {
		t.Errorf("one held for a moment: %+v, %v", v, err)
	}
}
