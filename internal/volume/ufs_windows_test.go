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

	// Each system's containers are told of the other's volumes.
	ext, err := s.Create("ext", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if ext.Kind() == KindUFS || !ext.HasDisk() {
		t.Errorf("an ordinary volume is of kind %q", ext.Kind())
	}
	if err := WrongSystem(ext, true); !strings.Contains(err.Error(), "type=ufs") {
		t.Error(err)
	}
	if err := WrongSystem(v, false); !strings.Contains(err.Error(), "volume bsd is for FreeBSD containers") {
		t.Error(err)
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
		if _, err := s.ForFreeBSD(name); err == nil || !strings.Contains(err.Error(), "for Linux containers") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(v.Disk()); err != nil {
			t.Errorf("%s: its disk: %v", name, err)
		}
	}

	s.CreateOpts("shared", Options{Size: 1 << 30, Shared: true})
	s.CreateOpts("tmp", Options{Driver: map[string]string{"type": "tmpfs", "device": "tmpfs"}})
	for name, want := range map[string]string{"shared": "is shared", "tmp": "--tmpfs", "none": "none"} {
		if _, err := s.ForFreeBSD(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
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
