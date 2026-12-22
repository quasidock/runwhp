//go:build windows

package volume

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/sharedmem"
	"github.com/quasidock/runwhp/internal/shmstream"
	"github.com/quasidock/runwhp/internal/winpipe"
)

// A shared volume's server.
//
// The server is a runwhp of its own, `runwhp __volume NAME`, whose guest
// has the volume's disk. It serves a named pipe, PipeName, on which each
// connection opens with a ServerRequest, a JSON line, answered by a
// ServerReply, another. A connect request's connection then carries FUSE
// frames, as package fuse's Forwarder and ServeStream speak them, between a
// container's runwhp and the server's guest, for as long as the container's
// guest runs; the server stops a while after its last such connection
// ends.
//
// A running container's runwhp whose VM has the volume's disk may serve
// the pipe too, its guest serving the volume, once another container
// needs it: see container.OpServeVolume. It answers status with Holder
// set, and refuses stop.

// Server requests' ops.
const (
	OpConnect = "connect"
	OpStatus  = "status"
	OpStop    = "stop"
	// OpResume is a connect that takes up the session Session, which a
	// container's guest handed on to the server as it ended.
	OpResume = "resume"
)

// ServerRequest opens a connection to a volume's server.
type ServerRequest struct {
	Op string `json:"op"`
	// Container is the container connecting, for status.
	Container string `json:"container,omitempty"`
	// Session is OpResume's.
	Session string `json:"session,omitempty"`
	// Memory, for a connect or a resume, says the client can carry its
	// frames through shared memory: MemoryVersion.
	Memory int `json:"memory,omitempty"`
}

// MemoryVersion is how package shmstream lays a stream out in memory. A
// client and a server that do not agree on it use the pipe.
const MemoryVersion = 1

// SharedMemory is memory a server shares with a client: Handle, a handle of
// the client's own process, which is the client's to close, to Total bytes.
type SharedMemory struct {
	Handle uint64 `json:"handle"`
	Total  uint64 `json:"total"`
}

// MemoryPart is the part of a SharedMemory that is one client's stream's:
// Size bytes, those shmstream.Size takes, at Offset. No Size means the
// server's guest gave none, and the pipe carries the frames.
type MemoryPart struct {
	Offset uint64 `json:"offset,omitempty"`
	Size   uint64 `json:"size,omitempty"`
}

// ServerReply answers a ServerRequest, and is the line a server starting
// writes on its ready handle.
type ServerReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Busy says another server serves the volume, or is starting; Held,
	// that a container's runwhp has its disk.
	Busy bool `json:"busy,omitempty"`
	Held bool `json:"held,omitempty"`
	// For status: the server's process, and the containers it serves.
	PID        int      `json:"pid,omitempty"`
	Clients    int      `json:"clients"`
	Containers []string `json:"containers,omitempty"`
	// Holder, for status, is the running container whose guest serves the
	// volume, as its VM has the disk, if not a server of the volume's own.
	Holder string `json:"holder,omitempty"`
	// Memory, answering a request with Memory, is the memory the frames
	// go through; the connection then only wakes a side that sleeps. Where
	// in it comes in a line of its own, a MemoryPart, once the server's
	// guest has said: that may take a while, which the client need not
	// wait out before it goes on.
	Memory *SharedMemory `json:"memory,omitempty"`
}

// ErrNoServer means no server serves the volume.
var ErrNoServer = errors.New("no server serves the volume")

// ErrServerBusy means another server holds the volume's server lock.
var ErrServerBusy = errors.New("another server holds the volume")

// PipeName is the pipe the server of the volume called name, in the store
// at root, serves: unique to the store and the volume, whose names are
// case-insensitive.
func PipeName(root, name string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(abs))))
	return `\\.\pipe\runwhp-` + hex.EncodeToString(sum[:8]) + "-vol-" + strings.ToLower(name)
}

// storeRoot is the store the volume is in.
func (v *Volume) storeRoot() string { return filepath.Dir(filepath.Dir(v.dir)) }

// PipeName is the pipe the volume's server serves.
func (v *Volume) PipeName() string { return PipeName(v.storeRoot(), v.Name) }

// Serving reports whether something serves the volume's pipe now: a
// running container that has its disk, or its server. It takes no
// instance of the pipe.
func (v *Volume) Serving() bool {
	_, err := os.Stat(v.PipeName())
	return !os.IsNotExist(err)
}

// Dir is the volume's directory, where its server keeps its lock and log.
func (v *Volume) Dir() string { return v.dir }

// HandoverPath is where a container's runwhp leaves the sessions its guest
// handed on as it ended, for the volume's server to take up.
func (v *Volume) HandoverPath() string { return filepath.Join(v.dir, "handover.json") }

// ask sends req to the volume's server and reads its reply, returning the
// connection, positioned after the reply.
func (v *Volume) ask(ctx context.Context, req ServerRequest) (net.Conn, ServerReply, error) {
	c, err := winio.DialPipeContext(ctx, v.PipeName())
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil, ServerReply{}, ErrNoServer
	}
	if err != nil {
		return nil, ServerReply{}, err
	}
	if d, ok := ctx.Deadline(); ok {
		c.SetDeadline(d)
	}
	line, _ := json.Marshal(req)
	if _, err := c.Write(append(line, '\n')); err != nil {
		c.Close()
		return nil, ServerReply{}, err
	}
	var rep ServerReply
	if err := readLine(c, &rep); err != nil {
		c.Close()
		return nil, ServerReply{}, fmt.Errorf("volume %s's server: %w", v.Name, err)
	}
	c.SetDeadline(time.Time{})
	return c, rep, nil
}

// readLine reads one JSON line from r into v, a byte at a time, so that
// nothing after it is read.
func readLine(r io.Reader, v any) error {
	var line []byte
	var b [1]byte
	for {
		if _, err := r.Read(b[:]); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
		if len(line) > 64<<10 {
			return errors.New("reply too long")
		}
		line = append(line, b[0])
	}
	return json.Unmarshal(line, v)
}

// ReadReply reads a ServerReply from r, as WriteReply writes it.
func ReadReply(r io.Reader) (ServerReply, error) {
	var rep ServerReply
	err := readLine(r, &rep)
	return rep, err
}

// ReadRequest reads a ServerRequest from r.
func ReadRequest(r io.Reader) (ServerRequest, error) {
	var req ServerRequest
	err := readLine(r, &req)
	return req, err
}

// WriteReply writes rep as a JSON line.
func WriteReply(w io.Writer, rep ServerReply) error {
	line, _ := json.Marshal(rep)
	_, err := w.Write(append(line, '\n'))
	return err
}

// Connect opens a connection to the volume's server for container id,
// which then carries FUSE frames. It returns ErrNoServer if none serves the
// volume.
//
// The connection is a winpipe one: its reads wait for the pipe on the
// thread that reads, rather than through go-winio's completion port and a
// goroutine, which made each request wait on two more hand-offs.
//
// It may be a *Connecting, whose frames cannot go yet.
func (v *Volume) Connect(ctx context.Context, id string) (io.ReadWriteCloser, error) {
	return v.connect(ctx, ServerRequest{Op: OpConnect, Container: id})
}

// Resume connects container id to the volume's server, as Connect does,
// to take up its session token, handed on to the server.
func (v *Volume) Resume(ctx context.Context, id, token string) (io.ReadWriteCloser, error) {
	c, err := v.connect(ctx, ServerRequest{Op: OpResume, Container: id, Session: token})
	if p, ok := c.(*Connecting); ok {
		return p.Finish()
	}
	return c, err
}

func (v *Volume) connect(ctx context.Context, req ServerRequest) (io.ReadWriteCloser, error) {
	if UseMemory() {
		req.Memory = MemoryVersion
	}
	c, err := winpipe.Dial(ctx, v.PipeName())
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil, ErrNoServer
	}
	if err != nil {
		return nil, err
	}
	// The connection closes if ctx ends while the server is asked.
	stop := context.AfterFunc(ctx, func() { c.Close() })
	line, _ := json.Marshal(req)
	var rep ServerReply
	_, err = c.Write(append(line, '\n'))
	if err == nil {
		if err = readLine(c, &rep); err != nil {
			err = fmt.Errorf("volume %s's server: %w", v.Name, err)
		}
	}
	if !stop() {
		c.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	if !rep.OK {
		c.Close()
		if rep.Busy {
			// The server is stopping.
			return nil, ErrNoServer
		}
		return nil, fmt.Errorf("volume %s's server: %s", v.Name, rep.Error)
	}
	if rep.Memory != nil {
		return &Connecting{c, rep.Memory}, nil
	}
	return c, nil
}

// Connecting is a connection to a volume's server that has taken it, and
// has yet to say through which part of the memory its frames go. Finish,
// or Close, must be called; nothing is read or written before.
type Connecting struct {
	io.ReadWriteCloser
	mem *SharedMemory
}

// finishWait bounds how long Finish waits.
const finishWait = 30 * time.Second

// Finish waits for the server to say so, and returns the connection that
// carries the frames.
func (p *Connecting) Finish() (io.ReadWriteCloser, error) {
	late := time.AfterFunc(finishWait, func() { p.ReadWriteCloser.Close() })
	var part MemoryPart
	err := readLine(p.ReadWriteCloser, &part)
	late.Stop()
	if err != nil {
		p.Close()
		return nil, fmt.Errorf("the volume's server gave no memory: %w", err)
	}
	return openMemory(p.ReadWriteCloser, p.mem, part)
}

// Close ends the connection, not finished.
func (p *Connecting) Close() error {
	windows.CloseHandle(windows.Handle(p.mem.Handle))
	return p.ReadWriteCloser.Close()
}

// UseMemory says whether shared volumes' requests may go through shared
// memory, as they do unless RUNWHP_VOLUME_SHM is 0.
func UseMemory() bool { return os.Getenv("RUNWHP_VOLUME_SHM") != "0" }

// MemoryConn is a connection to a volume's server whose frames go through
// memory the two share.
type MemoryConn struct {
	*shmstream.Stream
	mem *sharedmem.Memory
}

// openMemory makes the connection whose frames go through part of m, with
// c as its bell, or returns c if there is no part for them. It owns both.
func openMemory(c io.ReadWriteCloser, m *SharedMemory, part MemoryPart) (io.ReadWriteCloser, error) {
	if part.Size == 0 {
		windows.CloseHandle(windows.Handle(m.Handle))
		return c, nil
	}
	mem, err := sharedmem.Open(windows.Handle(m.Handle), 0, m.Total)
	if err != nil {
		windows.CloseHandle(windows.Handle(m.Handle))
		c.Close()
		return nil, err
	}
	b, err := mem.Bytes(part.Offset, part.Size)
	var s *shmstream.Stream
	if err == nil {
		s, err = shmstream.New(b, shmstream.Client, c)
	}
	if err != nil {
		mem.Close()
		c.Close()
		return nil, err
	}
	return &MemoryConn{s, mem}, nil
}

// Close ends the connection, and lets go of the memory.
func (m *MemoryConn) Close() error {
	err := m.Stream.Close()
	m.mem.Close()
	return err
}

// ServerStatus asks the volume's server how it is.
func (v *Volume) ServerStatus() (ServerReply, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, rep, err := v.ask(ctx, ServerRequest{Op: OpStatus})
	if err != nil {
		return ServerReply{}, err
	}
	c.Close()
	return rep, nil
}

// StopIdleServer stops the volume's server if it serves no container, and
// waits until it has let go of the disk. It reports whether a server
// stopped.
func (v *Volume) StopIdleServer() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, rep, err := v.ask(ctx, ServerRequest{Op: OpStop})
	if err != nil {
		return false
	}
	c.Close()
	return rep.OK
}

// LockServer takes the volume's server lock, which the server holds for
// as long as it runs, so that two never serve one volume. It returns
// ErrServerBusy if another holds it.
func (v *Volume) LockServer() (io.Closer, error) {
	path, err := windows.UTF16PtrFromString(filepath.Join(v.dir, "server.lock"))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, ErrServerBusy
	}
	if err != nil {
		return nil, fmt.Errorf("volume %s's server lock: %w", v.Name, err)
	}
	return handleCloser(h), nil
}

type handleCloser windows.Handle

func (h handleCloser) Close() error { return windows.CloseHandle(windows.Handle(h)) }
