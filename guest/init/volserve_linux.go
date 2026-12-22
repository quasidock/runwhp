//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/shmstream"
	"github.com/quasidock/runwhp/internal/volfs"
)

// sharedVolumeDir is where a guest serving a volume mounts its file system.
const sharedVolumeDir = "/volume"

// serveVolume is init's work in a guest booted with Spec.Serve set to
// ServeVolume: it mounts its one volume disk and serves the file system to
// the containers using the volume, each connection to
// guestspec.VolumePort a session of its own, until the host sends
// Control.Shutdown. shutdown then freezes the file system, as a
// container's guest freezes its volumes.
func serveVolume(spec *guestspec.Spec, ctl *controller) error {
	// The guests asking apply their processes' umasks themselves.
	syscall.Umask(0)
	if err := os.MkdirAll(sharedVolumeDir, 0o755); err != nil {
		return err
	}
	if t := spec.ServeTmpfs; t != nil {
		if err := mountTmpfsVolume(t.Options); err != nil {
			return err
		}
	} else {
		devices, err := waitDisks([]string{guestspec.VolumeSerial(0)})
		if err != nil {
			return err
		}
		dev := devices[guestspec.VolumeSerial(0)]
		openRCUExpedited()
		replay := needsRecovery(dev)
		if err := syscall.Mount(dev, sharedVolumeDir, "ext4", 0, volumeMountOpts); err != nil {
			return fmt.Errorf("mounting the volume disk (%s): %w", dev, err)
		}
		if replay {
			logf("the volume's journal was replayed: it was last used by a guest that did not stop cleanly")
		}
	}
	fd, err := syscall.Open(sharedVolumeDir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	storage.volumes = append(storage.volumes, fd)
	storage.volumeIndex = append(storage.volumeIndex, 0)
	vol, err := volfs.Open(sharedVolumeDir)
	if err != nil {
		return err
	}
	vol.SetCache(time.Duration(spec.ServeCache)*time.Millisecond, time.Duration(spec.ServeCacheMargin)*time.Millisecond)
	mem := openMemFiles()
	ctl.mem.Store(mem)
	go mem.reclaimLoop(spec.Reclaim, nil)

	if spec.ServeMemory {
		// Without it, the sessions go over vsock.
		if m, err := openVolumeMemory(unix.AT_FDCWD, "/sys", "/dev"); err != nil {
			logf("%v", err)
		} else {
			sharedVolumeMemory.Store(m)
		}
	}

	lfd, err := listenVsock(guestspec.VolumePort)
	if err != nil {
		return fmt.Errorf("vsock: %w", err)
	}
	var spin *spinner
	if spec.ServeSpin > 0 {
		spin = newSpinner(time.Duration(spec.ServeSpin) * time.Microsecond)
	}
	go acceptSessions(lfd, vol, spin, nil)
	// The sessions a container's guest handed on, before any is taken up.
	ilfd, err := listenVsock(guestspec.ImportPort)
	if err != nil {
		return fmt.Errorf("vsock: %w", err)
	}
	go acceptImports(ilfd, vol)
	debugf("serving the volume")
	ctl.send(guestspec.Event{Ready: true})
	ctl.waitShutdown()
	debugf("shutting down")
	return nil
}

// acceptSessions serves vol on each connection to lfd, a session of its
// own, until lfd is closed.
func acceptSessions(lfd int, vol *volfs.Volume, spin *spinner, hv *heldVolume) {
	for {
		nfd, _, err := unix.Accept4(lfd, unix.SOCK_CLOEXEC)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
			continue
		}
		if err != nil {
			if !errors.Is(err, unix.EBADF) && !errors.Is(err, unix.EINVAL) {
				logf("vsock: accept: %v", err)
			}
			return
		}
		// A buffer larger than vsock's 256 KiB keeps large reads and
		// writes flowing while each side handles what came before.
		unix.SetsockoptUint64(nfd, unix.AF_VSOCK, unix.SO_VM_SOCKETS_BUFFER_MAX_SIZE, vsockBuffer)
		unix.SetsockoptUint64(nfd, unix.AF_VSOCK, unix.SO_VM_SOCKETS_BUFFER_SIZE, vsockBuffer)
		// Blocking, so that the goroutine reading waits in read(2)
		// itself and serves what it reads at once, rather than being
		// woken by Go's poller, another hand-off.
		go serveSession(vol, &sessionConn{File: os.NewFile(uintptr(nfd), "vsock"), fd: nfd, spin: spin}, hv)
	}
}

// readHello reads a session's SessionHello line, a byte at a time, so that
// nothing after it is read.
func readHello(r io.Reader, hello *guestspec.SessionHello) error {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
		if len(line) > 4<<10 {
			return errors.New("hello too long")
		}
		line = append(line, b[0])
	}
	return json.Unmarshal(line, hello)
}

// handoverKeep is how long a guest serving a volume keeps the sessions
// handed on to it, for their guests to take up.
const handoverKeep = time.Minute

// acceptImports takes the sessions the host sends on lfd, handed on by a
// container's guest, each connection one volume's.
func acceptImports(lfd int, vol *volfs.Volume) {
	for {
		nfd, _, err := unix.Accept4(lfd, unix.SOCK_CLOEXEC)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
			continue
		}
		if err != nil {
			logf("vsock: accept: %v", err)
			return
		}
		f := os.NewFile(uintptr(nfd), "vsock")
		var reply guestspec.ImportReply
		var states []volfs.SessionState
		if err := json.NewDecoder(f).Decode(&states); err != nil {
			reply.Error = err.Error()
		} else if reply.Lost, err = vol.Import(states); err != nil {
			reply.Error = err.Error()
		} else {
			reply.Sessions = len(states)
			time.AfterFunc(handoverKeep, func() {
				if n := vol.DropImported(); n > 0 {
					logf("%d sessions handed on were never taken up", n)
				}
			})
		}
		line, _ := json.Marshal(reply)
		f.Write(append(line, '\n'))
		f.Close()
	}
}

// sessionConn is a session's blocking vsock socket. Closing a blocking
// file does not wake a read waiting on it, so Close shuts the socket down
// first, which does.
type sessionConn struct {
	*os.File
	fd   int
	spin *spinner
	once sync.Once
}

func (c *sessionConn) Close() error {
	c.once.Do(func() { unix.Shutdown(c.fd, unix.SHUT_RDWR) })
	return c.File.Close()
}

// Read keeps the vCPU busy for a while before it waits: the next request
// usually comes sooner than a halted vCPU wakes.
func (c *sessionConn) Read(p []byte) (int, error) {
	if c.spin != nil {
		c.spin.kick()
	}
	return c.File.Read(p)
}

// spinner keeps a vCPU from halting for a while after each kick, busy on a
// thread at SCHED_IDLE, which any other thread that wakes preempts at once:
// the kernel's vsock workers, and the sessions' readers. A request then
// reaches a running vCPU, which takes it about 50 µs sooner than a halted
// one wakes for it; the spinning stops a while after the last request, so an
// idle volume costs nothing.
type spinner struct {
	window int64        // how long to spin after a kick, ns
	until  atomic.Int64 // UnixNano the spinning stops
	wakes  []chan struct{}

	// streams are the sessions' streams in shared memory, which the
	// spinning threads look at for their readers.
	mu      sync.RWMutex
	streams []*shmstream.Stream
}

// add has the spinning threads look out for what st's reader waits for.
func (s *spinner) add(st *shmstream.Stream) {
	s.mu.Lock()
	s.streams = append(slices.Clone(s.streams), st)
	s.mu.Unlock()
	st.SetSpinner(s.kick)
}

// remove ends that: once it returns, no thread looks at st.
func (s *spinner) remove(st *shmstream.Stream) {
	s.mu.Lock()
	s.streams = slices.DeleteFunc(slices.Clone(s.streams), func(o *shmstream.Stream) bool { return o == st })
	s.mu.Unlock()
}

// look wakes the readers of the streams that have something to read.
func (s *spinner) look() {
	s.mu.RLock()
	for _, st := range s.streams {
		st.Look()
	}
	s.mu.RUnlock()
}

// arm has the streams' other sides ring for their readers, as no thread
// looks out for them any more.
func (s *spinner) arm() {
	s.mu.RLock()
	for _, st := range s.streams {
		st.Arm()
	}
	s.mu.RUnlock()
}

// newSpinner spins on every vCPU: the kernel's vsock workers, and the
// sessions' readers, run on whichever vCPU the interrupt or the wakeup
// finds, and one halted would still cost the wake.
func newSpinner(window time.Duration) *spinner {
	n := runtime.NumCPU()
	s := &spinner{window: int64(window)}
	// Each spinner holds a P while it spins: give the rest of init as
	// many again.
	runtime.GOMAXPROCS(runtime.GOMAXPROCS(0) + n)
	for cpu := range n {
		wake := make(chan struct{}, 1)
		s.wakes = append(s.wakes, wake)
		go s.run(cpu, wake)
	}
	return s
}

// kick spins for the window from now.
func (s *spinner) kick() {
	s.until.Store(time.Now().UnixNano() + s.window)
	for _, w := range s.wakes {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

func (s *spinner) run(cpu int, wake chan struct{}) {
	runtime.LockOSThread()
	var set unix.CPUSet
	set.Set(cpu)
	unix.SchedSetaffinity(0, &set)
	attr := unix.SchedAttr{Size: unix.SizeofSchedAttr, Policy: schedIdle}
	if err := unix.SchedSetAttr(0, &attr, 0); err != nil {
		// At normal priority it would hold up what it waits for.
		logf("serving the volume without spinning: SCHED_IDLE: %v", err)
		for range wake {
			s.arm()
		}
	}
	for range wake {
		for time.Now().UnixNano() < s.until.Load() {
			s.look()
			// PAUSE spares the core's other hyperthread.
			for range 4 {
				cpuPause()
			}
		}
		s.arm()
	}
}

// cpuPause executes PAUSE.
func cpuPause()

// schedIdle is Linux's SCHED_IDLE.
const schedIdle = 5

// mountTmpfsVolume mounts a tmpfs volume's tmpfs, with options as tmpfs
// takes them, and makes its _data directory, which containers see, with
// the mode, owner and group the options give, as Docker's local driver's
// tmpfs has them: 1777 and root's, unless they say otherwise.
func mountTmpfsVolume(options string) error {
	flags, data := tmpfsFlags(options)
	if err := syscall.Mount("tmpfs", sharedVolumeDir, "tmpfs", flags, data); err != nil {
		// As Docker words it.
		return fmt.Errorf("failed to mount local volume: mount tmpfs, data: %s: %w", options, err)
	}
	mode, uid, gid := uint64(0o1777), 0, 0
	for _, o := range strings.Split(options, ",") {
		k, v, _ := strings.Cut(o, "=")
		var err error
		switch k {
		case "mode":
			mode, err = strconv.ParseUint(v, 8, 32)
		case "uid":
			uid, err = strconv.Atoi(v)
		case "gid":
			gid, err = strconv.Atoi(v)
		}
		if err != nil {
			return fmt.Errorf("tmpfs option %s: %w", o, err)
		}
	}
	dataDir := sharedVolumeDir + "/" + guestspec.VolumeData
	if err := os.Mkdir(dataDir, 0o755); err != nil {
		return err
	}
	if err := os.Lchown(dataDir, uid, gid); err != nil {
		return err
	}
	return syscall.Chmod(dataDir, uint32(mode))
}

// sessionStream is what carries a session's frames: its connection, or
// memory shared with the container's runwhp. stop ends the reading alone.
type sessionStream struct {
	io.ReadWriteCloser
	stop func()
}

// serveSession serves one container's requests until its connection ends.
// hv, if set, is the volume the container has the disk of, which the
// session can be handed on from.
func serveSession(vol *volfs.Volume, conn *sessionConn, hv *heldVolume) {
	defer conn.Close()
	var hello guestspec.SessionHello
	if err := readHello(conn.File, &hello); err != nil {
		debugf("a session's hello: %v", err)
		return
	}
	stream := sessionStream{ReadWriteCloser: conn, stop: func() { unix.Shutdown(conn.fd, unix.SHUT_RD) }}
	if hello.Memory {
		m, err := giveMemory(conn, hv != nil)
		if err != nil {
			debugf("a session's memory: %v", err)
			return
		}
		if m != nil {
			defer m.free()
			stream = sessionStream{ReadWriteCloser: m, stop: m.CloseRead}
		}
	}
	start := time.Now()
	var s *volfs.Session
	var state fuse.StreamState
	if hello.Resume != "" {
		var ok bool
		if s, state, ok = vol.Resume(hello.Resume); !ok {
			logf("a session to take up, %s, was not handed on", hello.Resume)
			return
		}
		debugf("took up session %s", hello.Resume)
	} else {
		s = vol.NewSession()
	}
	// The containers cache neither names nor attributes, nor files' pages
	// past an open: another container may change any of them at any
	// time, and one acting on what it remembers, a file another removed
	// and made again, as SQLite's journal is, say, acts on the wrong file.
	// Unless they hold leases, which the session grants once their
	// breakers claim their role, and recalls before another's change.
	srv := &fuse.Server{FS: s, TimeGran: 1, NoKeepCache: true, Timeout: -1, Logf: debugf, Notes: s.Notes(), TimeServing: debug,
		Breaks: s.Breaks(), OnNote: s.Acked}
	srv.SetStreamState(state)
	var err error
	if hv != nil {
		hs := &heldSession{token: newToken(), s: s, srv: srv, moved: make(chan struct{}), release: make(chan struct{})}
		// Ending the reading alone wakes the read waiting, and leaves the
		// replies, and the note that the session moved, to go.
		hs.move = fuse.NewMove(stream.stop, s.Hold)
		if !hv.add(hs) {
			s.Close()
			return
		}
		err = fuse.ServeStreamMove(stream, srv, s.Close, hs.move)
		if errors.Is(err, fuse.ErrMoved) {
			// Idle: exportHeld exports it, then lets the stream end.
			close(hs.moved)
			<-hs.release
			return
		}
		hv.remove(hs)
	} else {
		err = fuse.ServeStream(stream, srv, s.Close)
	}
	s.Close()
	if err != nil {
		debugf("session of %v ended: %v", time.Since(start).Round(time.Millisecond), err)
	}
	if debug {
		debugf("%s; %s", srv.Stats(), vol.LeaseStats())
	}
}
