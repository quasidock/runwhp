//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/ext4"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/shmstream"
)

// TestVolumeMemoryAlloc gives out the memory a serving guest shares, here
// a loop device's without DAX, until none is left, and gives a part that
// was let go to the next, zeroed: each part is where on the device it says.
func TestVolumeMemoryAlloc(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root: run it in a container")
	}
	ownChildren(t)
	path := filepath.Join(t.TempDir(), "mem")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 64 << 20
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := ext4.Format(f, size, ext4.Options{Label: guestspec.VolumeMemoryLabel}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("losetup", "-f", "--show", path).CombinedOutput()
	if err != nil {
		t.Skipf("no loop device: %v %s", err, out)
	}
	loop := strings.TrimSpace(string(out))
	defer exec.Command("losetup", "-d", loop).Run()
	dev, err := os.Open(loop)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if l := ext4Label(int(dev.Fd())); l != guestspec.VolumeMemoryLabel {
		t.Fatalf("label %q", l)
	}
	fd, err := mountDetached("ext4", procFD(int(dev.Fd())), nil, unix.MOUNT_ATTR_NODEV)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	v := &volumeMemory{dirFD: fd}

	var parts [][]byte
	var offs []uint64
	for {
		mem, off, err := v.alloc(shmstream.Size)
		if err != nil {
			t.Logf("%d parts, then: %v", len(parts), err)
			break
		}
		for i, o := range offs {
			if off < o+shmstream.Size && o < off+shmstream.Size {
				t.Fatalf("part %d at %#x overlaps part %d at %#x", len(parts), off, i, o)
			}
		}
		if off%4096 != 0 || off+shmstream.Size > size || len(bytes.Trim(mem, "\x00")) != 0 {
			t.Fatalf("part %d at %#x is misplaced or not zeroed", len(parts), off)
		}
		for i := range mem {
			mem[i] = byte(len(parts) + 1)
		}
		parts, offs = append(parts, mem), append(offs, off)
		if len(parts) > size/shmstream.Size {
			t.Fatal("more parts than fit")
		}
	}
	if len(parts) < 50 {
		t.Fatalf("only %d containers have a part", len(parts))
	}
	got := make([]byte, 4096)
	for i, mem := range parts {
		unix.Msync(mem, unix.MS_SYNC)
		if _, err := f.ReadAt(got, int64(offs[i])); err != nil || !bytes.Equal(got, mem[:4096]) {
			t.Errorf("part %d is not at %#x: %v", i, offs[i], err)
		}
	}
	unix.Munmap(parts[7])
	mem, off, err := v.alloc(shmstream.Size)
	if err != nil {
		t.Fatalf("after one was let go: %v", err)
	}
	if off != offs[7] || len(bytes.Trim(mem, "\x00")) != 0 {
		t.Errorf("the part let go at %#x: got one at %#x, zeroed %v", offs[7], off, len(bytes.Trim(mem, "\x00")) == 0)
	}
	unix.Munmap(mem)
	for i, p := range parts {
		if i != 7 {
			unix.Munmap(p)
		}
	}
}
