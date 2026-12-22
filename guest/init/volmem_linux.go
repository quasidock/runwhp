//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/shmstream"
)

// volumeMemory is the file system of the memory init shares with the
// runwhps of the containers it serves, with DAX, so that a file's pages are
// the memory itself. It is mounted nowhere, so that a container whose
// guest serves its volume sees nothing of it: dirFD is its root.
type volumeMemory struct{ dirFD int }

// sharedVolumeMemory is the memory this guest shares, once it has any.
var sharedVolumeMemory atomic.Pointer[volumeMemory]

// plugged is closed once init has looked for the memory the host plugged
// into a container's guest, which plugOnce has it do once.
var (
	plugOnce sync.Once
	plugged  = make(chan struct{})
)

// memoryStream is a session's stream through the shared memory.
type memoryStream struct {
	*shmstream.Stream
	mem   []byte
	conn  *sessionConn // its bell
	looks time.Duration
}

// giveMemory answers a session's hello that asks for memory, on conn, and
// returns the stream through it, or nil if there is none to give and conn
// carries the frames. held says a container's guest serves the session,
// whose memory may still be on its way.
func giveMemory(conn *sessionConn, held bool) (*memoryStream, error) {
	if held {
		<-plugged
	}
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
	looks := readerLooks
	if held {
		looks = readerLooksHeld
	}
	return &memoryStream{st, mem, conn, looks}, nil
}

// readerLooks is how long a session's reader looks for the next request
// itself before it sleeps, and the spinner's threads look for it: waking it
// costs more than most requests take to come.
// In a container's guest it looks for less long, as it takes the
// container's processes' time.
const (
	readerLooks     = 100 * time.Microsecond
	readerLooksHeld = 50 * time.Microsecond
)

// lookers counts the readers that look. All but one of the vCPUs may be
// taken so, as the readers run at the usual priority: the others' work, the
// kernel's and, in a container's guest, the container's needs one.
var lookers atomic.Int32

// Read looks for the next request a while, if few enough others do, before
// it waits for it as the stream does.
func (m *memoryStream) Read(p []byte) (int, error) {
	if m.conn.spin != nil {
		if int(lookers.Add(1)) < runtime.NumCPU() {
			start := time.Now()
			for i := 1; ; i++ {
				if n, err := m.Buffered(); n > 0 || err != nil || m.Ended() != nil {
					break
				}
				shmstream.Pause()
				if i%16 == 0 && time.Since(start) > m.looks {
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

// findPluggedMemory finds the memory the host has put on the bus of a
// container's guest, which init keeps for as long as the guest runs.
func findPluggedMemory() error {
	h := hot.Load()
	if h == nil || h.root < 0 {
		return errors.New("the memory to serve volumes through: the container is still starting")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.rescan(); err != nil {
		return fmt.Errorf("the memory to serve volumes through: rescanning the bus: %w", err)
	}
	m, err := openVolumeMemory(h.root, "sys", "dev")
	if err != nil {
		return err
	}
	sharedVolumeMemory.Store(m)
	return nil
}

// openVolumeMemory finds the persistent memory whose file system has
// guestspec.VolumeMemoryLabel, once its driver has it, and mounts it. sys
// and dev are the guest's /sys and /dev, from the directory at.
func openVolumeMemory(at int, sys, dev string) (*volumeMemory, error) {
	node := -1
	if !poll(5*time.Second, func() bool {
		for _, name := range blockDevices(at, sys) {
			if !strings.HasPrefix(name, "pmem") {
				continue
			}
			fd, err := unix.Openat(at, dev+"/"+name, unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if err != nil {
				continue
			}
			if ext4Label(fd) == guestspec.VolumeMemoryLabel {
				node = fd
				return true
			}
			unix.Close(fd)
		}
		return false
	}) {
		return nil, errors.New("the memory to serve volumes through is not there: the kernel may lack virtio-pmem")
	}
	defer unix.Close(node)
	fd, err := mountDetached("ext4", procFD(node), map[string]string{"dax": "always"},
		unix.MOUNT_ATTR_NODEV|unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NOEXEC)
	if err != nil {
		return nil, fmt.Errorf("mounting the memory to serve volumes through: %w", err)
	}
	return &volumeMemory{dirFD: fd}, nil
}

// procFD is a path that reaches what fd refers to, in init's own /proc or
// the container's, where init is.
func procFD(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

// blockDevices lists the guest's block devices, by name.
func blockDevices(at int, sys string) []string {
	fd, err := unix.Openat(at, sys+"/block", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	f := os.NewFile(uintptr(fd), "block")
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	return names
}

// mountDetached mounts source, of type fstype, nowhere, and returns the
// file system's root.
func mountDetached(fstype, source string, options map[string]string, attrs int) (int, error) {
	fs, err := unix.Fsopen(fstype, unix.FSOPEN_CLOEXEC)
	if err != nil {
		return -1, err
	}
	defer unix.Close(fs)
	if err := unix.FsconfigSetString(fs, "source", source); err != nil {
		return -1, err
	}
	for k, v := range options {
		if err := unix.FsconfigSetString(fs, k, v); err != nil {
			return -1, fmt.Errorf("%s=%s: %w", k, v, err)
		}
	}
	if err := unix.FsconfigCreate(fs); err != nil {
		return -1, err
	}
	return unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, attrs)
}

// ext4Label is the label of the ext4 file system on the device fd, or "".
func ext4Label(fd int) string {
	var sb [0x88]byte
	if n, err := unix.Pread(fd, sb[:], 1024); n < len(sb) || err != nil || sb[0x38] != 0x53 || sb[0x39] != 0xef {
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
