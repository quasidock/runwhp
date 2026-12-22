//go:build windows

package vmm

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/ext4"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/sharedmem"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
	"github.com/quasidock/runwhp/internal/volume"
	"github.com/quasidock/runwhp/internal/winpipe"
)

// volumeMemorySize is how much memory a guest serving volumes shares with
// the runwhps of the containers it serves. None of it is committed until
// it is used: each container takes about a MiB.
const volumeMemorySize = 64 << 20

// volumeMemoryMap is memory a guest serving volumes shares with the
// runwhps of the containers it serves, and the device through which the
// guest finds it: persistent memory with a file system, whose files the
// guest's init can map, as the kernel gives a program no other way to a
// range of physical memory.
type volumeMemoryMap struct {
	mem *sharedmem.Memory
	dev *virtio.Pmem
}

func newVolumeMemory() (*volumeMemoryMap, error) {
	mem, err := sharedmem.New(volumeMemorySize)
	if err != nil {
		return nil, err
	}
	if err := ext4.Format(sharedWriter{mem}, volumeMemorySize, ext4.Options{Label: guestspec.VolumeMemoryLabel}); err != nil {
		mem.Close()
		return nil, fmt.Errorf("the memory volumes are served through: %w", err)
	}
	return &volumeMemoryMap{mem: mem}, nil
}

// place maps the memory into the guest with mapShared, vm.Prepared's or
// vm.Probe's, and makes its device.
func (v *volumeMemoryMap) place(mapShared func(*sharedmem.Memory) (uint64, error)) error {
	gpa, err := mapShared(v.mem)
	if err != nil {
		return err
	}
	v.dev = &virtio.Pmem{Start: gpa, Size: v.mem.Size()}
	return nil
}

// give gives the process at the other end of the pipe c a handle to the
// memory.
func (v *volumeMemoryMap) give(c net.Conn) (*volume.SharedMemory, error) {
	pc, ok := c.(*winpipe.Conn)
	if !ok {
		return nil, errors.New("not a pipe")
	}
	pid, err := pc.ClientPID()
	if err != nil {
		return nil, err
	}
	p, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, pid)
	if err != nil {
		return nil, fmt.Errorf("opening process %d: %w", pid, err)
	}
	defer windows.CloseHandle(p)
	h, err := v.mem.Give(p)
	if err != nil {
		return nil, fmt.Errorf("sharing memory with process %d: %w", pid, err)
	}
	return &volume.SharedMemory{Handle: uint64(h), Total: v.mem.Size()}, nil
}

// plugVolumeMemory gives the running guest probe reaches memory to serve
// volumes through, as a volume's own guest has from its boot, for init to
// find as it rescans the bus.
func plugVolumeMemory(probe *vm.Probe) (*volumeMemoryMap, error) {
	if probe.FreeSlots() == 0 {
		return nil, errors.New("the guest has no room for another device")
	}
	v, err := newVolumeMemory()
	if err != nil {
		return nil, err
	}
	if err := v.place(probe.MapShared); err != nil {
		v.close()
		return nil, err
	}
	if _, err := probe.AddDevice(v.dev); err != nil {
		// The memory stays the machine's, with nothing to name it.
		return nil, err
	}
	return v, nil
}

// close closes the memory, unless it is a machine's: then that does.
func (v *volumeMemoryMap) close() {
	if v != nil && v.dev == nil {
		v.mem.Close()
	}
}

// sharedWriter writes to shared memory, committing what it writes to.
type sharedWriter struct{ mem *sharedmem.Memory }

func (w sharedWriter) WriteAt(p []byte, off int64) (int, error) {
	b, err := w.mem.Bytes(uint64(off), uint64(len(p)))
	if err != nil {
		return 0, err
	}
	return copy(b, p), nil
}
