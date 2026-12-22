//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/memplug"
)

// In a guest that grows, the kernel's /proc/meminfo gives what the guest
// has now, 256 MiB at first, rather than the container's memory, and a
// program that sizes itself from it, kubelet sizing its node among them,
// comes out small. So init serves the container a meminfo of its own, as
// LXCFS does: a FUSE file system that only init's mount fd holds, never
// attached in init's tree, whose meminfo the container's process moves
// over its own /proc's as it starts. Its execs join that mount namespace,
// and see it too.

// memView is the view of the container's meminfo, or nil.
var memView *meminfoView

type meminfoView struct {
	// ready is closed once the view is mounted, or has failed to be;
	// mount and tree are not to be read before.
	ready chan struct{}
	mount int // the file system's detached mount, or -1
	// tree is a clone of the view's meminfo alone, detached, for the
	// container's process to move over its /proc/meminfo, or -1.
	tree int
	// current and stat are the container's cgroup's memory.current and
	// memory.stat, opened at the first read.
	current, stat *os.File
	// bufs are render's, for the guest's meminfo, memory.stat and
	// memory.current.
	bufs [3][]byte
	mem  *memFiles
	// limit is the container's memory, as MemTotal gives it.
	limit func() uint64
}

// startMemView starts mounting the view, once the container's cgroup is
// made and before its root hides /dev's devtmpfs; the rest of the root's
// making goes on meanwhile. Failing, the container sees the guest's
// meminfo, as before.
func startMemView(mem *memFiles) {
	if cgroup == nil || mem == nil || mem.meminfo == nil {
		return
	}
	dev, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		logf("the container's /proc/meminfo: opening /dev/fuse: %v; it shows the guest's", err)
		return
	}
	v := &meminfoView{ready: make(chan struct{}), mount: -1, tree: -1, mem: mem, limit: containerMemory()}
	memView = v
	go func() {
		defer close(v.ready)
		err := v.open(dev)
		if err == nil {
			v.tree, err = v.clone()
		}
		if err != nil {
			logf("the container's /proc/meminfo: %v; it shows the guest's", err)
			v.close()
		}
	}()
}

// containerMemory returns what gives the container's memory: its limit,
// as the host last set it; for a member without one, the guest's own
// container's, whose memory it shares.
func containerMemory() func() uint64 {
	var host *os.File
	if asMember && pod != nil {
		if fd, err := unix.Openat(int(pod.dir.Fd()), "container/memory.max", unix.O_RDONLY|unix.O_CLOEXEC, 0); err == nil {
			host = os.NewFile(uintptr(fd), "memory.max")
		}
	}
	return func() uint64 {
		if l := growLimit.Load(); l > 0 || host == nil {
			return l
		}
		data, _ := read(host)
		n, _ := strconv.ParseUint(string(bytes.TrimSpace(data)), 10, 64)
		return n
	}
}

// openCgroupFiles opens the container's memory.current and memory.stat,
// at the first read: they are there once the container's limits have
// enabled the memory controller, after the view is mounted.
func (v *meminfoView) openCgroupFiles() error {
	open := func(name string) (*os.File, error) {
		fd, err := unix.Openat(int(cgroup.dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, fmt.Errorf("opening the container's %s: %w", name, err)
		}
		return os.NewFile(uintptr(fd), name), nil
	}
	if v.current == nil {
		f, err := open("memory.current")
		if err != nil {
			return err
		}
		v.current = f
	}
	if v.stat == nil {
		f, err := open("memory.stat")
		if err != nil {
			return err
		}
		v.stat = f
	}
	return nil
}

// open mounts the file system dev, a /dev/fuse connection, serves.
func (v *meminfoView) open(dev int) error {
	fs, err := unix.Fsopen("fuse", unix.FSOPEN_CLOEXEC)
	if err != nil {
		unix.Close(dev)
		return fmt.Errorf("fsopen: %w", err)
	}
	defer unix.Close(fs)
	// allow_other, for the container's every user; default_permissions,
	// for the kernel to hold them to the files' modes.
	// Named as findmnt shows it: runwhp on /proc/meminfo type fuse.runwhp.
	for _, kv := range [][2]string{{"source", "runwhp"}, {"subtype", "runwhp"}, {"fd", strconv.Itoa(dev)}, {"rootmode", "40000"}, {"user_id", "0"}, {"group_id", "0"}} {
		if err := unix.FsconfigSetString(fs, kv[0], kv[1]); err != nil {
			unix.Close(dev)
			return fmt.Errorf("setting the mount's %s: %w", kv[0], err)
		}
	}
	for _, flag := range []string{"allow_other", "default_permissions"} {
		if err := unix.FsconfigSetFlag(fs, flag); err != nil {
			unix.Close(dev)
			return fmt.Errorf("setting the mount's %s: %w", flag, err)
		}
	}
	if err := unix.FsconfigCreate(fs); err != nil {
		unix.Close(dev)
		return fmt.Errorf("making the file system: %w", err)
	}
	srv := &fuse.Server{
		FS:       fuse.NewFiles(map[string]func() ([]byte, error){"meminfo": v.render}),
		DirectIO: true,
		// Its names and attributes never change.
		Timeout: time.Hour,
		Logf:    debugf,
	}
	go serveFuseDev(dev, srv)
	mount, err := unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_RDONLY|unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV|unix.MOUNT_ATTR_NOEXEC)
	if err != nil {
		// The connection ends with the last mount: closing fs ends it,
		// and the server with it.
		return fmt.Errorf("fsmount: %w", err)
	}
	v.mount = mount
	return nil
}

func (v *meminfoView) close() {
	for _, f := range []*os.File{v.current, v.stat} {
		if f != nil {
			f.Close()
		}
	}
	for _, fd := range []*int{&v.mount, &v.tree} {
		if *fd >= 0 {
			unix.Close(*fd)
			*fd = -1
		}
	}
}

// render is the container's meminfo now. The server calls it from one
// goroutine.
func (v *meminfoView) render() ([]byte, error) {
	guest, err := readReusing(v.mem.meminfo, &v.bufs[0])
	if err != nil {
		return nil, err
	}
	limit := v.limit()
	if limit == 0 {
		return bytes.Clone(guest), nil
	}
	if err := v.openCgroupFiles(); err != nil {
		debugf("the container's /proc/meminfo: %v", err)
		return bytes.Clone(guest), nil
	}
	stat, err := readReusing(v.stat, &v.bufs[1])
	if err != nil {
		return nil, err
	}
	cur, err := readReusing(v.current, &v.bufs[2])
	if err != nil {
		return nil, err
	}
	current, _ := strconv.ParseUint(string(bytes.TrimSpace(cur)), 10, 64)
	return memplug.Meminfo(guest, stat, limit, current), nil
}

// readReusing reads a whole file from its start into *buf, which it grows
// as it must, and returns what it read, in *buf.
func readReusing(f *os.File, buf *[]byte) ([]byte, error) {
	if f == nil {
		return nil, os.ErrNotExist
	}
	if *buf == nil {
		*buf = make([]byte, 8192)
	}
	for {
		n, err := f.ReadAt(*buf, 0)
		if err != nil && err != io.EOF {
			return nil, err
		}
		if n < len(*buf) {
			return (*buf)[:n], nil
		}
		*buf = make([]byte, 2*len(*buf))
	}
}

// clone returns a mount of the view's meminfo alone, detached, for one
// process to move over its /proc/meminfo: a move takes it.
func (v *meminfoView) clone() (int, error) {
	fd, err := unix.OpenTree(v.mount, "meminfo", unix.OPEN_TREE_CLONE|unix.O_CLOEXEC)
	if err != nil {
		return -1, fmt.Errorf("cloning its meminfo: %w", err)
	}
	return fd, nil
}

// meminfoMount is the mount the container's process makes of the view, or
// false if there is none; the caller closes fd once the process has
// started.
func meminfoMount() (op mountOp, fd int, ok bool) {
	v := memView
	if v == nil {
		return mountOp{}, -1, false
	}
	<-v.ready
	// The clone made while the root was made, for the first process; a
	// later one clones its own.
	fd, v.tree = v.tree, -1
	if fd < 0 && v.mount >= 0 {
		var err error
		if fd, err = v.clone(); err != nil {
			logf("the container's /proc/meminfo: %v; it shows the guest's", err)
		}
	}
	if fd < 0 {
		return mountOp{}, -1, false
	}
	// After /proc is its own: procMounts come first. A move that fails
	// leaves the guest's.
	return mountOp{target: "/proc/meminfo", move: true, fd: fd, optional: true}, fd, true
}

// serveFuseDev serves requests on dev, a /dev/fuse connection, one at a
// time, until the file system's last mount goes.
func serveFuseDev(dev int, srv *fuse.Server) {
	defer unix.Close(dev)
	// The kernel will not read a request into less than a write of
	// max_write would take.
	req := make([]byte, fuse.MaxPages*4096+4096)
	reply := make([]byte, 128<<10)
	for {
		n, err := unix.Read(dev, req)
		switch {
		case errors.Is(err, syscall.EINTR), errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.EAGAIN):
			// ENOENT: a request that was interrupted.
			continue
		case errors.Is(err, syscall.ENODEV):
			return // unmounted
		case err != nil:
			logf("reading /dev/fuse: %v", err)
			return
		}
		if notice := fuse.OpenNotice(req[:n]); notice != nil {
			if _, err := unix.Write(dev, notice); err != nil {
				debugf("notifying /dev/fuse: %v", err)
			}
		}
		m := srv.Serve(req[:n], [][]byte{reply})
		if m == 0 {
			continue
		}
		if _, err := unix.Write(dev, reply[:m]); err != nil && !errors.Is(err, syscall.ENOENT) {
			debugf("answering /dev/fuse: %v", err)
		}
	}
}
