package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// The host's folders. FreeBSD has no virtio-fs, but its fusefs has a program
// serve a file system through /dev/fuse, in the protocol virtio-fs carries:
// init passes each request on to the host, over a connection of the control
// link, and its answer back. The file system holds every share, by its
// number, outside the container's root, and nullfs shows each where the
// container has it. Both are modules of the kernel, on the boot disk.

// sharesDir is where the shares are, each at its number.
const sharesDir = "/s"

const (
	sysKldload = 304
	// fuseTimeout is how long the kernel waits for an answer before it gives
	// the file system up, in seconds: the longest it takes. A host asleep,
	// or a laptop on a slow network drive, answers late.
	fuseTimeout = 600
	// frameHeader is what package fuse puts before each message on a stream:
	// its length, and the room for its answer.
	frameHeader = 8
)

// loadModule has the kernel load one of its modules from the boot disk.
func loadModule(name string) error {
	p, err := unix.BytePtrFromString("/" + name)
	if err != nil {
		return err
	}
	if _, _, e := unix.Syscall(sysKldload, uintptr(unsafe.Pointer(p)), 0, 0); e != 0 && e != unix.EEXIST {
		return fmt.Errorf("loading the kernel module %s: %w", name, e)
	}
	return nil
}

// sharePump passes a FUSE session's messages between the kernel and the
// host.
type sharePump struct {
	dev  int // /dev/fuse, whose reads do not wait
	conn int // the connection with the host, whose reads do

	sending sync.Mutex // each frame is written whole

	mu      sync.Mutex
	own     map[uint64]chan fuse.Errno // init's own requests that wait for an answer
	waiting map[uint64]bool            // and the kernel's
	next    uint64
	dead    bool // the host is gone: init answers, with errors
}

// ownRequest marks the numbers of init's own requests: the kernel counts
// its own up from 1.
const ownRequest = 1 << 63

// mountShares mounts the shares, with owner the owner of host files without
// one of their own, "UID:GID".
func mountShares(spec *guestspec.Spec, owner string) (*sharePump, error) {
	for _, m := range []string{guestspec.FuseModule, guestspec.NullModule} {
		if err := loadModule(m); err != nil {
			return nil, err
		}
	}
	debugf("fusefs and nullfs are loaded")
	stream, err := openStream(guestspec.StreamShares)
	if err != nil {
		return nil, err
	}
	dev, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("opening /dev/fuse: %w", err)
	}
	conn, err := unix.FcntlInt(stream.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	stream.Close()
	if err == nil {
		err = unix.SetNonblock(conn, false)
	}
	if err != nil {
		return nil, err
	}
	p := &sharePump{dev: dev, conn: conn, own: map[uint64]chan fuse.Errno{}, waiting: map[uint64]bool{}}
	go p.replies()
	slots, err := mapSlots(spec.FreeBSD.Slots)
	if err != nil {
		logf("the host's folders go over the control link: %v", err)
	}
	if len(slots) > 0 {
		p.throughSlots(slots)
	} else {
		go p.requests()
	}
	// Without access times, which the kernel would write to each file read.
	err = mountAt("fusefs", "/dev/fuse", sharesDir, mntNoAtime, text("fd", strconv.Itoa(dev)), flag("allow_other"), flag("default_permissions"),
		text("linux_errnos", "1"), text("timeout=", strconv.Itoa(fuseTimeout)), text("fsname=", "runwhp"))
	if err != nil {
		return nil, err
	}
	if err := p.setxattr(1, guestspec.OwnerXattr, []byte(owner)); err != nil {
		return nil, fmt.Errorf("setting the owner of the host's files: %w", err)
	}
	debugf("the host's folders are mounted")
	return p, nil
}

// requests passes on what the kernel asks, until the file system is
// unmounted.
func (p *sharePump) requests() {
	defer unix.Shutdown(p.conn, unix.SHUT_WR) // the host's server ends
	buf := make([]byte, frameHeader+fuse.MaxFrame)
	for {
		n, ok := p.kernelNext(buf[frameHeader:])
		if !ok {
			return
		}
		if !p.expect(buf[frameHeader : frameHeader+n]) {
			continue
		}
		if err := p.send(buf[:frameHeader+n]); err != nil {
			logf("the host's folders: sending a request: %v", err)
			p.fail()
		}
	}
}

// expect notes that the kernel waits for an answer to msg, if it does, or
// refuses it once the host is gone, and returns false.
func (p *sharePump) expect(msg []byte) bool {
	unique, answered := binary.LittleEndian.Uint64(msg[8:]), fuse.Answered(fuse.Opcode(msg))
	p.mu.Lock()
	dead := p.dead
	if !dead && answered {
		p.waiting[unique] = true
	}
	p.mu.Unlock()
	if dead && answered {
		p.refuse(unique)
	}
	return !dead
}

// answer gives the kernel the host's answer to a request of its.
func (p *sharePump) answer(msg []byte) {
	p.mu.Lock()
	delete(p.waiting, binary.LittleEndian.Uint64(msg[8:]))
	p.mu.Unlock()
	// One the kernel no longer waits for is refused, as after a signal.
	if _, err := unix.Write(p.dev, msg); err != nil {
		debugf("the host's folders: an answer the kernel does not take: %v", err)
	}
}

// refuse answers the kernel's request unique with an error.
func (p *sharePump) refuse(unique uint64) {
	var b [16]byte
	binary.LittleEndian.PutUint32(b[:], uint32(len(b)))
	e := -int32(fuse.EIO)
	binary.LittleEndian.PutUint32(b[4:], uint32(e))
	binary.LittleEndian.PutUint64(b[8:], unique)
	unix.Write(p.dev, b[:])
}

// send sends the frame whose message is b past frameHeader.
func (p *sharePump) send(b []byte) error {
	binary.LittleEndian.PutUint32(b, uint32(len(b)-frameHeader))
	binary.LittleEndian.PutUint32(b[4:], fuse.MaxFrame)
	p.sending.Lock()
	defer p.sending.Unlock()
	for len(b) > 0 {
		n, err := unix.Write(p.conn, b)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// fdReader reads a descriptor whose reads wait.
type fdReader int

func (fd fdReader) Read(b []byte) (int, error) {
	for {
		n, err := unix.Read(int(fd), b)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if n == 0 && err == nil {
			err = io.EOF
		}
		return max(n, 0), err
	}
}

// replies passes back what the host answers.
func (p *sharePump) replies() {
	defer p.fail()
	r := bufio.NewReaderSize(fdReader(p.conn), 256<<10)
	var h [frameHeader]byte
	buf := make([]byte, fuse.MaxFrame)
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			debugf("the host's folders: no more answers: %v", err)
			return
		}
		n := binary.LittleEndian.Uint32(h[:])
		if n < 16 || n > fuse.MaxFrame {
			logf("the host's folders: an answer of %d bytes", n)
			return
		}
		msg := buf[:n]
		if _, err := io.ReadFull(r, msg); err != nil {
			logf("the host's folders: an answer cut short: %v", err)
			return
		}
		unique := binary.LittleEndian.Uint64(msg[8:])
		if unique&ownRequest == 0 {
			p.answer(msg)
			continue
		}
		p.mu.Lock()
		c := p.own[unique]
		delete(p.own, unique)
		p.mu.Unlock()
		if c != nil {
			c <- fuse.Errno(-int32(binary.LittleEndian.Uint32(msg[4:])))
		}
	}
}

// fail has what waits for the host fail, now and from now on.
func (p *sharePump) fail() {
	p.mu.Lock()
	p.dead = true
	own, waiting := p.own, p.waiting
	p.own, p.waiting = map[uint64]chan fuse.Errno{}, map[uint64]bool{}
	p.mu.Unlock()
	unix.Shutdown(p.conn, unix.SHUT_RDWR)
	for _, c := range own {
		c <- fuse.EIO
	}
	for u := range waiting {
		p.refuse(u)
	}
}

// setxattr sends the host's server a SETXATTR of the root of the shares, as
// process pid: messages of init's own, which FreeBSD's attributes, user and
// system alone, have no name for.
func (p *sharePump) setxattr(pid uint32, name string, value []byte) error {
	b := make([]byte, frameHeader, frameHeader+64+len(name)+len(value))
	le := binary.LittleEndian
	c := make(chan fuse.Errno, 1)
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		return fuse.EIO
	}
	p.next++
	unique := p.next | ownRequest
	p.own[unique] = c
	p.mu.Unlock()
	b = le.AppendUint32(b, uint32(40+8+len(name)+1+len(value)))
	b = le.AppendUint32(b, fuse.OpSetxattr)
	b = le.AppendUint64(b, unique)
	b = le.AppendUint64(b, fuse.RootID)
	b = append(b, make([]byte, 8)...) // root
	b = le.AppendUint32(b, pid)
	b = append(b, make([]byte, 4)...)
	b = le.AppendUint32(b, uint32(len(value)))
	b = le.AppendUint32(b, 0)
	b = append(append(b, name...), 0)
	b = append(b, value...)
	if err := p.send(b); err != nil {
		return err
	}
	if e := <-c; e != 0 {
		return e
	}
	return nil
}

// makeFile makes the file p of the container for a mount to go on, and
// returns where it is.
func makeFile(p string) (string, error) {
	if _, err := makeDir(filepath.Dir(p)); err != nil {
		return "", err
	}
	host, err := inRoot(p)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(host); err == nil {
		if fi.IsDir() {
			return "", errors.New("it is a directory in the container, and a file on the host")
		}
		return host, nil
	}
	f, err := os.OpenFile(host, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return "", err
	}
	points.add(host)
	return host, f.Close()
}

// extraDir is where the root of the i-th other image is.
func extraDir(i int) string { return filepath.Join(volumesDir, "x"+strconv.Itoa(i)) }

// shareSource is what a mount shows: a host folder or file, or a path of
// another image.
func shareSource(m guestspec.Mount) (string, error) {
	if m.Kind != guestspec.MountLayers {
		return filepath.Join(sharesDir, strconv.Itoa(m.Share)), nil
	}
	if len(m.Layers) != 1 {
		return "", errors.New("a FreeBSD container mounts the files of one image")
	}
	p, err := guestproc.Resolve(extraDir(m.Layers[0]), filepath.Clean("/"+m.Path))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("%s: %w", m.Path, os.ErrNotExist)
	}
	return p, nil
}

// bindShare mounts what m shows at m.Target.
func bindShare(m guestspec.Mount) error {
	from, err := shareSource(m)
	if err != nil {
		return err
	}
	file := m.File
	if m.Kind == guestspec.MountLayers {
		if fi, err := os.Stat(from); err == nil {
			file = !fi.IsDir()
		}
		if err := loadModule(guestspec.NullModule); err != nil {
			return err
		}
	}
	var target string
	if file {
		target, err = makeFile(m.Target)
	} else if target, err = makeDir(m.Target); err == nil && m.CopyUp {
		if err := fillVolume(target, from); err != nil {
			return fmt.Errorf("filling the host's folder: %w", err)
		}
	}
	if err != nil {
		return err
	}
	flags := 0
	if m.ReadOnly {
		flags |= mntReadOnly
	}
	return mountAt("nullfs", "", target, flags, text("target", from))
}

// bindOwner is who host files without an owner of their own belong to, as
// for a Linux container.
func bindOwner(spec *guestspec.Spec) (string, error) {
	user, err := guestproc.ResolveUser(root, spec)
	if err != nil {
		return "", err
	}
	if spec.BindOwner != "" {
		owner, err := guestproc.LookupUser(root, spec.BindOwner)
		switch {
		case err == nil:
			user = owner
		case spec.BindOwnerOptional:
			logf("the host's files belong to the container's user: %v", err)
		default:
			return "", fail(guestspec.ExitRuntime, "the owner of the host's files: %v", err)
		}
	}
	return fmt.Sprintf("%d:%d", user.UID, user.GID), nil
}
