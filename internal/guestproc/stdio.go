//go:build linux || freebsd

package guestproc

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// Terminal is how a system makes pseudo-terminals, and the group that owns
// them, tty's.
type Terminal struct {
	Open  func() (master, slave *os.File, err error)
	Group int
}

// Slave is the path of the process's terminal, if it has one.
func (s *Stdio) Slave() string { return s.child[0].Name() }

// Stdio connects the container process to the console ports, through pipes
// or, with a terminal, through a pseudo-terminal. The process never gets a
// port itself: a port can be open only once at a time, so the process could
// not reopen /dev/stdout or /dev/stdin.
type Stdio struct {
	child           []*os.File // the process's fds 0, 1 and 2
	closeAfterStart []*os.File // init's copies of the process's ends
	// closeAfterEnd is init's copy of a terminal's slave, which it keeps
	// open while the process runs: a pty master reads EIO whenever no
	// slave is open, as when systemd, PID 1, keeps none between the lines
	// it writes to /dev/console, and the output would end there.
	// containerd's console waits through EIO until the process is gone.
	closeAfterEnd []*os.File
	Master        *os.File // the pty master, with a terminal
	outputs       []*output
}

// NewStdio sets up the process's standard streams and starts relaying them.
// uid owns the terminal, if spec asks for one, which term makes.
func NewStdio(spec *guestspec.Spec, ports map[string]*os.File, uid uint32, term Terminal) (*Stdio, error) {
	s := &Stdio{}
	stdin := ports[guestspec.PortStdin] // nil unless spec.Stdin
	if spec.TTY {
		master, slave, err := term.Open()
		if err != nil {
			return nil, fmt.Errorf("creating the terminal: %w", err)
		}
		// Like login does: the user owns the terminal, group tty.
		if err := slave.Chown(int(uid), term.Group); err != nil {
			Debugf("chown of the terminal: %v", err)
		}
		if spec.Rows > 0 && spec.Cols > 0 {
			if err := SetWinsize(master, spec.Rows, spec.Cols); err != nil {
				Logf("setting the terminal size: %v", err)
			}
		}
		s.Master = master
		s.child = []*os.File{slave, slave, slave}
		s.closeAfterEnd = []*os.File{slave}
		s.output(ports[guestspec.PortStdout], master)
		if stdin != nil {
			go relay(master, stdin)
		}
		return s, nil
	}

	// The pipes are the user's, as runc makes them: a process can open its
	// own by name, /dev/stderr say, as nginx does.
	own := func(f *os.File) {
		if runtime.GOOS == "freebsd" {
			return // a pipe has no owner, and opening /dev/stderr takes none
		}
		if err := f.Chown(int(uid), -1); err != nil {
			Debugf("chown of a standard stream: %v", err)
		}
	}
	if stdin != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		own(r)
		s.child = append(s.child, r)
		s.closeAfterStart = append(s.closeAfterStart, r)
		go func() {
			relay(w, stdin)
			w.Close()
		}()
	} else {
		devnull, err := os.Open("/dev/null")
		if err != nil {
			return nil, err
		}
		s.child = append(s.child, devnull)
		s.closeAfterStart = append(s.closeAfterStart, devnull)
	}
	for _, name := range []string{guestspec.PortStdout, guestspec.PortStderr} {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		own(w)
		s.child = append(s.child, w)
		s.closeAfterStart = append(s.closeAfterStart, w)
		s.output(ports[name], r)
	}
	return s, nil
}

// FDs are the process's descriptors 0, 1 and 2, for ForkExec.
func (s *Stdio) FDs() []uintptr {
	fds := make([]uintptr, len(s.child))
	for i, f := range s.child {
		fds[i] = f.Fd()
	}
	return fds
}

func (s *Stdio) output(port, src *os.File) {
	o := &output{dst: port, src: src, ended: make(chan struct{})}
	s.outputs = append(s.outputs, o)
	go o.relay()
}

// Started closes init's copies of the process's ends, so that the output
// relays reach end of file once every process holding them is gone: all of
// them if err says the process did not start.
func (s *Stdio) Started(err error) {
	for _, f := range s.closeAfterStart {
		f.Close()
	}
	if err != nil {
		s.ended()
	}
}

// ended closes the copies init kept while the process ran.
func (s *Stdio) ended() {
	for _, f := range s.closeAfterEnd {
		f.Close()
	}
	s.closeAfterEnd = nil
}

// Wait waits, once the process has ended, until its output has been passed
// on, however slowly the host takes it. It waits for the output to end as
// well, as it does once no process has it open, but no longer than limit: a
// process left behind may keep it open. It reports whether it ended.
func (s *Stdio) Wait(limit time.Duration) bool {
	s.ended()
	deadline := time.After(limit)
	ended := true
	for _, o := range s.outputs {
		owed := o.owed()
		select {
		case <-o.ended:
			continue
		case <-deadline:
			// The rest get no more time than it takes to pass on what the
			// process wrote.
			deadline = closedTimer
		}
		if !o.waitPassed(owed) {
			ended = false
		}
	}
	return ended
}

// closedTimer is a deadline that has passed.
var closedTimer = func() <-chan time.Time {
	c := make(chan time.Time)
	close(c)
	return c
}()

// output passes on one of a process's output streams.
type output struct {
	dst, src *os.File
	ended    chan struct{} // closed once src has ended, and all of it is passed on

	mu     sync.Mutex
	taken  int64 // read from src
	passed int64 // and written to dst, or dropped, dst having failed
}

// outputMoved counts the bytes of output passed on, whoever's they are.
var outputMoved atomic.Int64

// owed is how much of the stream has been read once all that waits in src
// now has been: a stream's reads hold the lock, so none is in between.
func (o *output) owed() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	var waiting int32
	if err := Ioctl(o.src, tiocinq, unsafe.Pointer(&waiting)); err != nil {
		Debugf("what waits in %s: %v", o.src.Name(), err)
	}
	return o.taken + int64(waiting)
}

// waitPassed waits until the stream has been passed on up to owed, or has
// ended, which it reports.
func (o *output) waitPassed(owed int64) bool {
	t := time.NewTicker(5 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-o.ended:
			return true
		default:
		}
		o.mu.Lock()
		passed := o.passed
		o.mu.Unlock()
		if passed >= owed {
			return false
		}
		<-t.C
	}
}

// relay copies src to dst until src ends: end of file for a pipe, EIO for a
// pty master whose last slave is closed. If dst fails, it keeps reading and
// drops the data, so that the process is not left blocked. Reads of up to 64
// KiB, a pipe's capacity, turn many small writes by the process into few
// writes to dst.
func (o *output) relay() {
	defer close(o.ended)
	rc, err := o.src.SyscallConn()
	if err != nil {
		Logf("relaying %s: %v", o.src.Name(), err)
		return
	}
	buf := make([]byte, 64<<10)
	failed := false
	for {
		var n int
		var rerr error
		if err := rc.Read(func(fd uintptr) bool {
			o.mu.Lock()
			defer o.mu.Unlock()
			for {
				if n, rerr = syscall.Read(int(fd), buf); rerr != syscall.EINTR {
					break
				}
			}
			if n > 0 {
				o.taken += int64(n)
			}
			return rerr != syscall.EAGAIN
		}); err != nil || rerr != nil || n <= 0 {
			return
		}
		if !failed {
			if _, err := o.dst.Write(buf[:n]); err != nil {
				Debugf("relay to %s: %v", o.dst.Name(), err)
				failed = true
			}
		}
		o.mu.Lock()
		o.passed += int64(n)
		o.mu.Unlock()
		outputMoved.Add(int64(n))
	}
}

// relay copies a process's input from src, a port or a connection, to dst
// until src ends. If dst fails, it keeps reading and drops the data, so that
// the writer on the other side of src is not left blocked.
func relay(dst, src *os.File) {
	buf := make([]byte, 64<<10)
	failed := false
	for {
		n, err := src.Read(buf)
		if n > 0 && !failed {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				Debugf("relay to %s: %v", dst.Name(), werr)
				failed = true
			}
		}
		if err != nil {
			return
		}
	}
}

// SetWinsize gives the terminal f a size.
func SetWinsize(f *os.File, rows, cols uint16) error {
	ws := struct{ row, col, xpixel, ypixel uint16 }{rows, cols, 0, 0}
	return Ioctl(f, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

// Ioctl leaves f in non-blocking mode, which f.Fd() would not.
func Ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// NullStdio gives a process /dev/null for all three streams.
func NullStdio() (*Stdio, error) {
	devnull, err := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("opening /dev/null: %w", err)
	}
	return &Stdio{child: []*os.File{devnull, devnull, devnull}, closeAfterStart: []*os.File{devnull}}, nil
}
