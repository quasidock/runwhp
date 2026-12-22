//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/shmstream"
)

// volumeMemoryDir is where init mounts the memory it shares with the
// runwhps of the containers it serves.
const volumeMemoryDir = "/volmem"

// volumeMemory is that memory's file system, mounted with DAX, so that a
// file's pages are the memory itself.
type volumeMemory struct{ dirFD int }

// sharedVolumeMemory is the memory this guest shares, once it has any.
var sharedVolumeMemory atomic.Pointer[volumeMemory]

// memoryStream is a session's stream through the shared memory.
type memoryStream struct {
	*shmstream.Stream
	mem  []byte
	conn *sessionConn // its bell
}

// giveMemory answers a session's hello that asks for memory, on conn, and
// returns the stream through it, or nil if there is none to give and conn
// carries the frames.
func giveMemory(conn *sessionConn) (*memoryStream, error) {
	var reply guestspec.SessionMemory
	var mem []byte
	err := errors.New("the guest shares no memory")
	if v := sharedVolumeMemory.Load(); v != nil {
		if mem, reply.Offset, err = v.alloc(shmstream.Size); err == nil {
			reply.Size = shmstream.Size
		}
	}
	if err != nil {
		reply = guestspec.SessionMemory{Error: err.Error()}
	}
	line, _ := json.Marshal(reply)
	if _, err := conn.File.Write(append(line, '\n')); err != nil || mem == nil {
		if mem != nil {
			unix.Munmap(mem)
		}
		return nil, err
	}
	st, err := shmstream.New(mem, shmstream.Server, conn.File)
	if err != nil {
		unix.Munmap(mem)
		return nil, err
	}
	if conn.spin != nil {
		conn.spin.add(st)
	}
	return &memoryStream{st, mem, conn}, nil
}

// readerLooks is how long a session's reader looks for the next request
// itself before it sleeps, and the spinner's threads look for it: waking it
// costs more than most requests take to come.
const readerLooks = 100 * time.Microsecond

// lookers counts the readers that look. All but one of the vCPUs may be
// taken so, as the readers run at the usual priority: the others' work, and
// the kernel's, needs one.
var lookers atomic.Int32

// Read looks for the next request a while, if few enough others do, before
// it waits for it as the stream does.
func (m *memoryStream) Read(p []byte) (int, error) {
	if m.conn.spin != nil {
		if int(lookers.Add(1)) < max(runtime.NumCPU(), 2) {
			start := time.Now()
			for i := 1; ; i++ {
				if n, err := m.Buffered(); n > 0 || err != nil || m.Ended() != nil {
					break
				}
				shmstream.Pause()
				if i%16 == 0 && time.Since(start) > readerLooks {
					break
				}
			}
		}
		lookers.Add(-1)
	}
	return m.Stream.Read(p)
}

// free gives the memory back once the session has ended, and the
// container's runwhp has let go of it: it is another session's next.
func (m *memoryStream) free() {
	m.Close()
	<-m.Gone()
	if m.conn.spin != nil {
		m.conn.spin.remove(m.Stream)
	}
	unix.Munmap(m.mem)
}

// openVolumeMemory finds the persistent memory whose file system has
// guestspec.VolumeMemoryLabel, once its driver has it, and mounts it.
func openVolumeMemory() (*volumeMemory, error) {
	dev := ""
	if !poll(5*time.Second, func() bool {
		disks, _ := filepath.Glob("/sys/block/pmem*")
		for _, d := range disks {
			p := "/dev/" + filepath.Base(d)
			if ext4Label(p) == guestspec.VolumeMemoryLabel {
				dev = p
				return true
			}
		}
		return false
	}) {
		return nil, errors.New("the guest has no memory to share: its kernel may lack virtio-pmem")
	}
	if err := os.MkdirAll(volumeMemoryDir, 0o700); err != nil {
		return nil, err
	}
	if err := syscall.Mount(dev, volumeMemoryDir, "ext4", syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC, "dax=always"); err != nil {
		return nil, fmt.Errorf("mounting the shared memory (%s): %w", dev, err)
	}
	fd, err := unix.Open(volumeMemoryDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return &volumeMemory{dirFD: fd}, nil
}

// ext4Label is the label of the ext4 file system on dev, or "".
func ext4Label(dev string) string {
	f, err := os.Open(dev)
	if err != nil {
		return ""
	}
	defer f.Close()
	var sb [0x88]byte
	if _, err := f.ReadAt(sb[:], 1024); err != nil || sb[0x38] != 0x53 || sb[0x39] != 0xef {
		return ""
	}
	return string(bytes.TrimRight(sb[0x78:0x88], "\x00"))
}

// alloc maps n bytes of the memory, one run of zeroed blocks, and returns
// where in the memory it lies. The file has no name: unmapping it gives
// its blocks back.
func (v *volumeMemory) alloc(n int) (mem []byte, off uint64, err error) {
	fd, err := unix.Openat(v.dirFD, ".", unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, 0, err
	}
	defer unix.Close(fd)
	if err := unix.Fallocate(fd, 0, 0, int64(n)); err != nil {
		return nil, 0, err
	}
	// Written, so that no fault later converts an extent.
	zero := make([]byte, 64<<10)
	for at := 0; at < n; {
		w, err := unix.Pwrite(fd, zero[:min(len(zero), n-at)], int64(at))
		if err != nil {
			return nil, 0, err
		}
		at += w
	}
	if err := unix.Fsync(fd); err != nil {
		return nil, 0, err
	}
	if off, err = soleExtent(fd, uint64(n)); err != nil {
		return nil, 0, err
	}
	mem, err = unix.Mmap(fd, 0, n, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED|unix.MAP_POPULATE)
	return mem, off, err
}

// fiemap is struct fiemap with room for two extents.
type fiemap struct {
	start, length                      uint64
	flags, mapped, extentCount, unused uint32
	extents                            [2]struct {
		logical, physical, length uint64
		_                         [2]uint64
		flags                     uint32
		_                         [3]uint32
	}
}

const (
	fsIocFiemap     = 0xc020660b
	fiemapFlagSync  = 1
	fiemapUnwritten = 0x800
)

// soleExtent is where the file fd's first n bytes lie on its disk, if
// they lie there in one piece.
func soleExtent(fd int, n uint64) (uint64, error) {
	m := fiemap{length: n, flags: fiemapFlagSync, extentCount: 2}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIocFiemap, uintptr(unsafe.Pointer(&m))); e != 0 {
		return 0, fmt.Errorf("asking where a file lies: %w", e)
	}
	if x := m.extents[0]; m.mapped != 1 || x.logical != 0 || x.length < n || x.flags&fiemapUnwritten != 0 {
		return 0, fmt.Errorf("the shared memory has no %d bytes in one piece", n)
	}
	return m.extents[0].physical, nil
}
