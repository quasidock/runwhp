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

// pump passes a FUSE session's messages between the kernel and the host.
type pump struct {
	name string // the file system's, for messages
	dev  int    // /dev/fuse, whose reads do not wait
	conn int    // the connection with the host, whose reads do

	sending sync.Mutex // each frame is written whole

	mu      sync.Mutex
	own     map[uint64]chan []byte // init's own requests that wait for an answer
	waiting map[uint64]bool        // and the kernel's
	next    uint64
	dead    bool // the host is gone: init answers, with errors
}

// ownRequest marks the numbers of init's own requests: the kernel counts
// its own up from 1.
const ownRequest = 1 << 63

// mountShares mounts the shares, with owner the owner of host files without
// one of their own, "UID:GID".
func mountShares(spec *guestspec.Spec, owner string) (*pump, error) {
	p, err := mountServed(spec, guestspec.StreamShares, "the host's folders", sharesDir)
	if err != nil {
		return nil, err
	}
	if err := p.setxattr(1, guestspec.OwnerXattr, []byte(owner)); err != nil {
		return nil, fmt.Errorf("setting the owner of the host's files: %w", err)
	}
	return p, nil
}

// mountServed mounts on dir the file system whose requests the host answers
// on stream, and in the slots that are its.
func mountServed(spec *guestspec.Spec, stream, name, dir string) (*pump, error) {
	for _, m := range []string{guestspec.FuseModule, guestspec.NullModule} {
		if err := loadModule(m); err != nil {
			return nil, err
		}
	}
	f, err := openStream(stream)
	if err != nil {
		return nil, err
	}
	dev, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("opening /dev/fuse: %w", err)
	}
	conn, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	f.Close()
	if err == nil {
		err = unix.SetNonblock(conn, false)
	}
	if err != nil {
		return nil, err
	}
	p := &pump{name: name, dev: dev, conn: conn, own: map[uint64]chan []byte{}, waiting: map[uint64]bool{}}
	go p.replies()
	if slots := slotsOf(spec.FreeBSD.Slots, stream); len(slots) > 0 {
		p.throughSlots(slots)
	} else {
		go p.requests()
	}
	// Without access times, which the kernel would write to each file read.
	err = mountAt("fusefs", "/dev/fuse", dir, mntNoAtime, text("fd", strconv.Itoa(dev)), flag("allow_other"), flag("default_permissions"),
		text("linux_errnos", "1"), text("timeout=", strconv.Itoa(fuseTimeout)), text("fsname=", "runwhp"))
	if err != nil {
		return nil, err
	}
	debugf("%s: mounted on %s", name, dir)
	return p, nil
}

// requests passes on what the kernel asks, until the file system is
// unmounted.
func (p *pump) requests() {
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
			logf("%s: sending a request: %v", p.name, err)
			p.fail()
		}
	}
}

// expect notes that the kernel waits for an answer to msg, if it does, or
// refuses it once the host is gone, and returns false.
func (p *pump) expect(msg []byte) bool {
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
func (p *pump) answer(msg []byte) {
	p.mu.Lock()
	delete(p.waiting, binary.LittleEndian.Uint64(msg[8:]))
	p.mu.Unlock()
	// One the kernel no longer waits for is refused, as after a signal.
	if _, err := unix.Write(p.dev, msg); err != nil {
		debugf("%s: an answer the kernel does not take: %v", p.name, err)
	}
}

// refuse answers the kernel's request unique with an error.
func (p *pump) refuse(unique uint64) {
	var b [16]byte
	binary.LittleEndian.PutUint32(b[:], uint32(len(b)))
	e := -int32(fuse.EIO)
	binary.LittleEndian.PutUint32(b[4:], uint32(e))
	binary.LittleEndian.PutUint64(b[8:], unique)
	unix.Write(p.dev, b[:])
}

// send sends the frame whose message is b past frameHeader.
func (p *pump) send(b []byte) error {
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
func (p *pump) replies() {
	defer p.fail()
	r := bufio.NewReaderSize(fdReader(p.conn), 256<<10)
	var h [frameHeader]byte
	buf := make([]byte, fuse.MaxFrame)
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			debugf("%s: no more answers: %v", p.name, err)
			return
		}
		n := binary.LittleEndian.Uint32(h[:])
		if n < 16 || n > fuse.MaxFrame {
			logf("%s: an answer of %d bytes", p.name, n)
			return
		}
		msg := buf[:n]
		if _, err := io.ReadFull(r, msg); err != nil {
			logf("%s: an answer cut short: %v", p.name, err)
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
			c <- append([]byte(nil), msg...)
		}
	}
}

// fail has what waits for the host fail, now and from now on.
func (p *pump) fail() {
	p.mu.Lock()
	p.dead = true
	own, waiting := p.own, p.waiting
	p.own, p.waiting = map[uint64]chan []byte{}, map[uint64]bool{}
	p.mu.Unlock()
	unix.Shutdown(p.conn, unix.SHUT_RDWR)
	for _, c := range own {
		c <- nil
	}
	for u := range waiting {
		p.refuse(u)
	}
}

// ask sends the host's server a request of init's own, as process pid, and
// returns what it answers.
func (p *pump) ask(pid, op uint32, node uint64, body []byte) ([]byte, error) {
	le := binary.LittleEndian
	c := make(chan []byte, 1)
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		return nil, fuse.EIO
	}
	p.next++
	unique := p.next | ownRequest
	p.own[unique] = c
	p.mu.Unlock()
	const header = 40
	b := make([]byte, frameHeader, frameHeader+header+len(body))
	b = le.AppendUint32(b, uint32(header+len(body)))
	b = le.AppendUint32(b, op)
	b = le.AppendUint64(b, unique)
	b = le.AppendUint64(b, node)
	b = append(b, make([]byte, 8)...) // root
	b = le.AppendUint32(b, pid)
	b = append(b, make([]byte, 4)...)
	b = append(b, body...)
	if err := p.send(b); err != nil {
		return nil, err
	}
	const replyHeader = 16
	reply := <-c
	if len(reply) < replyHeader {
		return nil, fuse.EIO
	}
	if e := fuse.Errno(-int32(le.Uint32(reply[4:]))); e != 0 {
		return nil, e
	}
	return reply[replyHeader:], nil
}

// setxattr sends a SETXATTR of the file system's root: messages of init's
// own, which FreeBSD's attributes, user and system alone, have no name for.
func (p *pump) setxattr(pid uint32, name string, value []byte) error {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(value)))
	b = append(append(append(b, 0, 0, 0, 0), name...), 0)
	_, err := p.ask(pid, fuse.OpSetxattr, fuse.RootID, append(b, value...))
	return err
}

// lock takes the lock that flock(2) would on the file system's root, for as
// long as it takes, and returns what lets go of it. FreeBSD's kernel keeps
// such locks to itself; those of every container that uses a volume have to
// be the volume's.
func (p *pump) lock() (func(), error) {
	le := binary.LittleEndian
	out, err := p.ask(1, fuse.OpOpendir, fuse.RootID, make([]byte, 8))
	if err != nil {
		return nil, err
	}
	if len(out) < 8 {
		return nil, fuse.EIO
	}
	fh := le.Uint64(out)
	request := func(kind uint32) []byte {
		b := le.AppendUint64(le.AppendUint64(nil, fh), 1) // the owner
		b = le.AppendUint64(le.AppendUint64(b, 0), fuse.LockToEnd)
		b = le.AppendUint32(le.AppendUint32(b, kind), 1) // the process
		return le.AppendUint32(le.AppendUint32(b, fuse.LockFlock), 0)
	}
	if _, err := p.ask(1, fuse.OpSetlkw, fuse.RootID, request(fuse.FreeBSDLockWrite)); err != nil {
		return nil, err
	}
	return func() {
		p.ask(1, fuse.OpSetlk, fuse.RootID, request(fuse.FreeBSDLockUnlock))
		p.ask(1, fuse.OpReleasedir, fuse.RootID, append(le.AppendUint64(nil, fh), make([]byte, 16)...))
	}, nil
}

// servedDir is where the i-th volume is, if others serve its files.
func servedDir(i int) string { return filepath.Join(volumesDir, "s"+strconv.Itoa(i)) }

// mountServedVolume mounts the i-th volume, whose files others serve, and has
// it ready for the container: what a new one has at the start is made by
// one container of those that may be starting with it at once.
func mountServedVolume(spec *guestspec.Spec, m guestspec.Mount, target string) error {
	dir := servedDir(m.Volume)
	p := servedVolumes[m.Volume]
	if p == nil {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		var err error
		if p, err = mountServed(spec, guestspec.VolumeStream(m.Volume), "volume "+m.Name, dir); err != nil {
			return err
		}
		servedVolumes[m.Volume] = p
	}
	data := filepath.Join(dir, guestspec.VolumeData)
	unlock, err := p.lock()
	if err != nil {
		return fmt.Errorf("locking it: %w", err)
	}
	if err = os.Mkdir(data, 0o755); errors.Is(err, os.ErrExist) {
		err = nil
	}
	if err == nil && !m.NoCopy {
		err = fillVolume(target, data)
	}
	unlock()
	if err != nil {
		return fmt.Errorf("filling volume %s: %w", m.Name, err)
	}
	flags := 0
	if m.ReadOnly {
		flags |= mntReadOnly
	}
	return mountAt("nullfs", "", target, flags, text("target", data))
}

// servedVolumes are those mounted, by number.
var servedVolumes = map[int]*pump{}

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
