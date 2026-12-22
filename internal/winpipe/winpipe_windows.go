// Package winpipe is a named pipe client and server whose reads and writes
// wait for the pipe on the thread that calls them. go-winio's go through a
// completion port, which one goroutine of its own waits on, and then hands
// each result to the goroutine that asked: a hand-off between threads that
// costs a shared volume's request tens of microseconds each way.
//
// Each connection's handle is opened for overlapped I/O, so that a read and
// a write can wait at once, but is tied to no completion port: an I/O
// started on it signals an event of its connection's own, made once, which
// the caller waits on. A connection takes one read and one write at a time.
package winpipe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Conn is one end of a pipe.
type Conn struct {
	h      windows.Handle
	r, w   op
	closed atomic.Bool
	once   sync.Once

	dmu     sync.Mutex
	timer   *time.Timer
	expired atomic.Bool // the deadline has passed
}

// op is one direction's I/O: its OVERLAPPED, with a manual-reset event,
// lives as long as the connection, so no I/O allocates.
type op struct {
	mu sync.Mutex
	ov windows.Overlapped
}

func newConn(h windows.Handle) (*Conn, error) {
	c := &Conn{h: h}
	for _, o := range []*op{&c.r, &c.w} {
		ev, err := windows.CreateEvent(nil, 1, 0, nil)
		if err != nil {
			c.closeEvents()
			windows.CloseHandle(h)
			return nil, err
		}
		o.ov.HEvent = ev
	}
	return c, nil
}

func (c *Conn) closeEvents() {
	for _, o := range []*op{&c.r, &c.w} {
		if o.ov.HEvent != 0 {
			windows.CloseHandle(o.ov.HEvent)
			o.ov.HEvent = 0
		}
	}
}

// Read reads what the pipe has, waiting for something if it has nothing.
func (c *Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	for {
		if c.closed.Load() {
			return 0, net.ErrClosed
		}
		if c.expired.Load() {
			return 0, os.ErrDeadlineExceeded
		}
		var n uint32
		err := windows.ReadFile(c.h, p, &n, &c.r.ov)
		if err == windows.ERROR_IO_PENDING {
			err = windows.GetOverlappedResult(c.h, &c.r.ov, &n, true)
		}
		if err != nil {
			return int(n), c.readErr(err)
		}
		if n > 0 {
			return int(n), nil
		}
		// A write of nothing at the other end.
	}
}

func (c *Conn) readErr(err error) error {
	switch {
	case c.expired.Load():
		return os.ErrDeadlineExceeded
	case c.closed.Load():
		return net.ErrClosed
	case err == windows.ERROR_BROKEN_PIPE, err == windows.ERROR_PIPE_NOT_CONNECTED, err == windows.ERROR_NO_DATA:
		return io.EOF
	}
	return &os.PathError{Op: "read", Path: "pipe", Err: err}
}

// Write writes all of p, waiting while the pipe is full.
func (c *Conn) Write(p []byte) (int, error) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	written := 0
	for written < len(p) {
		if c.closed.Load() {
			return written, net.ErrClosed
		}
		if c.expired.Load() {
			return written, os.ErrDeadlineExceeded
		}
		var n uint32
		err := windows.WriteFile(c.h, p[written:], &n, &c.w.ov)
		if err == windows.ERROR_IO_PENDING {
			err = windows.GetOverlappedResult(c.h, &c.w.ov, &n, true)
		}
		written += int(n)
		if err != nil {
			if c.expired.Load() {
				return written, os.ErrDeadlineExceeded
			}
			if c.closed.Load() {
				return written, net.ErrClosed
			}
			if err == windows.ERROR_BROKEN_PIPE || err == windows.ERROR_NO_DATA || err == windows.ERROR_PIPE_NOT_CONNECTED {
				return written, io.ErrClosedPipe
			}
			return written, &os.PathError{Op: "write", Path: "pipe", Err: err}
		}
	}
	return written, nil
}

// ClientPID is the process at the client's end, of a server's connection.
func (c *Conn) ClientPID() (uint32, error) {
	var pid uint32
	err := windows.GetNamedPipeClientProcessId(c.h, &pid)
	return pid, err
}

// Close ends the connection: a read or write waiting returns
// net.ErrClosed.
func (c *Conn) Close() error {
	c.once.Do(func() {
		c.closed.Store(true)
		c.SetDeadline(time.Time{})
		// Cancel until both directions are idle: an I/O may be starting
		// as the first cancel comes.
		for _, o := range []*op{&c.r, &c.w} {
			for !o.mu.TryLock() {
				windows.CancelIoEx(c.h, nil)
				time.Sleep(time.Millisecond)
			}
		}
		windows.CloseHandle(c.h)
		c.closeEvents()
		c.r.mu.Unlock()
		c.w.mu.Unlock()
	})
	return nil
}

// Dial connects to the pipe called name, waiting while every instance of
// it is busy, until ctx ends. A pipe no server serves fails with an error
// that wraps windows.ERROR_FILE_NOT_FOUND.
func Dial(ctx context.Context, name string) (*Conn, error) {
	u16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	for {
		// SECURITY_ANONYMOUS: the server may not act as the caller.
		h, err := windows.CreateFile(u16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_ANONYMOUS, 0)
		if err == nil {
			return newConn(h)
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, &os.PathError{Op: "open", Path: name, Err: err}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Addr is a pipe's name, as net.Conn and net.Listener report it.
type Addr string

func (a Addr) Network() string { return "pipe" }
func (a Addr) String() string  { return string(a) }

func (c *Conn) LocalAddr() net.Addr  { return Addr("pipe") }
func (c *Conn) RemoteAddr() net.Addr { return Addr("pipe") }

// SetDeadline makes reads and writes that wait past t fail with
// os.ErrDeadlineExceeded, and fail at once once t has passed; the zero t
// clears it. The I/O waiting is cancelled, so what it read or wrote by
// then is lost, which suits the handshakes it is meant for.
func (c *Conn) SetDeadline(t time.Time) error {
	c.dmu.Lock()
	defer c.dmu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.expired.Store(false)
	if t.IsZero() {
		return nil
	}
	d := time.Until(t)
	if d <= 0 {
		c.expired.Store(true)
		return nil
	}
	c.timer = time.AfterFunc(d, func() {
		c.expired.Store(true)
		windows.CancelIoEx(c.h, nil)
	})
	return nil
}

func (c *Conn) SetReadDeadline(t time.Time) error  { return c.SetDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.SetDeadline(t) }

// Listener serves a pipe: one instance of it waits for a client at all
// times, so that a client never finds none and takes the server for gone.
type Listener struct {
	name    string
	name16  *uint16
	sa      *windows.SecurityAttributes
	bufSize uint32

	mu     sync.Mutex     // held by Accept
	next   atomic.Uintptr // the instance waiting for a client
	ov     windows.Overlapped
	closed atomic.Bool
}

// Listen serves the pipe called name, which only the users sddl lets in
// may open, with buffers of bufSize bytes each way. It fails if the pipe
// is served already.
func Listen(name, sddl string, bufSize int) (*Listener, error) {
	return listen(name, sddl, bufSize, true)
}

// Join serves the pipe called name as Listen does, even while another
// process of this user's still has connections of it: the pipe, and its
// security, then stay what that process made them. It fails if the pipe is
// not this user's own. Nothing says whether the other process still takes
// clients, which then go to either: the caller has to know it does not.
func Join(name, sddl string, bufSize int) (*Listener, error) {
	l, err := listen(name, sddl, bufSize, false)
	if err != nil {
		return nil, err
	}
	err = ownPipe(windows.Handle(l.next.Load()))
	if err != nil {
		l.Close()
		return nil, &os.PathError{Op: "listen", Path: name, Err: err}
	}
	return l, nil
}

// ownPipe checks that the pipe h is an instance of was made by this user.
func ownPipe(h windows.Handle) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if !owner.Equals(u.User.Sid) {
		return fmt.Errorf("the pipe belongs to %s", owner)
	}
	return nil
}

func listen(name, sddl string, bufSize int, first bool) (*Listener, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	name16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	l := &Listener{name: name, name16: name16, bufSize: uint32(bufSize),
		sa: &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	l.ov.HEvent = ev
	h, err := l.instance(first)
	if err != nil {
		windows.CloseHandle(ev)
		return nil, &os.PathError{Op: "listen", Path: name, Err: err}
	}
	l.next.Store(uintptr(h))
	return l, nil
}

func (l *Listener) instance(first bool) (windows.Handle, error) {
	flags := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		flags |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	return windows.CreateNamedPipe(l.name16, flags,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, l.bufSize, l.bufSize, 0, l.sa)
}

// Accept waits for a client and returns its connection.
func (l *Listener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		h := windows.Handle(l.next.Load())
		err := windows.ConnectNamedPipe(h, &l.ov)
		if err == windows.ERROR_IO_PENDING {
			var n uint32
			err = windows.GetOverlappedResult(h, &l.ov, &n, true)
		}
		if err == windows.ERROR_PIPE_CONNECTED {
			err = nil
		}
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		// Another instance waits before this one is handed out.
		next, nerr := l.instance(false)
		if nerr != nil {
			return nil, &os.PathError{Op: "listen", Path: l.name, Err: nerr}
		}
		l.next.Store(uintptr(next))
		if err != nil {
			// The client went before it was connected.
			windows.CloseHandle(h)
			continue
		}
		return newConn(h)
	}
}

// Close stops serving the pipe; connections made stay.
func (l *Listener) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	// Cancel until Accept lets go: it may be starting to wait as the
	// first cancel comes.
	for !l.mu.TryLock() {
		windows.CancelIoEx(windows.Handle(l.next.Load()), nil)
		time.Sleep(time.Millisecond)
	}
	defer l.mu.Unlock()
	windows.CloseHandle(windows.Handle(l.next.Load()))
	windows.CloseHandle(l.ov.HEvent)
	return nil
}

func (l *Listener) Addr() net.Addr { return Addr(l.name) }
