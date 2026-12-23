//go:build windows

package volume

import (
	"errors"
	"os"
	"strings"
	"testing"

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
