//go:build windows

package vmm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volume"
)

// noteFail notes whether a write failed.
type noteFail struct {
	io.Writer
	failed bool
}

func (w *noteFail) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err != nil {
		w.failed = true
	}
	return n, err
}

// readJSONLine reads one JSON line from r into v, a byte at a time, so
// that nothing after it is read.
func readJSONLine(r io.Reader, v any) error {
	var line []byte
	var b [1]byte
	for len(line) < 4<<10 {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return err
		}
		if b[0] == '\n' {
			return json.Unmarshal(line, v)
		}
		line = append(line, b[0])
	}
	return errors.New("line too long")
}

// volumeRelay serves a volume's pipe for the guest serving the volume,
// the volume's own or a running container's: each connect carries a
// container's FUSE frames to the guest, and the replies back.
type volumeRelay struct {
	// dial connects to the guest's port serving the volume.
	dial func(ctx context.Context) (io.ReadWriteCloser, error)
	// holder is the container whose guest serves the volume, as its VM
	// has the disk, or "" for a server of the volume's own.
	holder string
	// stops takes the connections asking the server to stop; nil, a
	// stop is refused, as a container serving its volume does not stop
	// for it.
	stops chan net.Conn
	// shared, if set, is memory the guest shares with the containers'
	// runwhps, for their frames.
	shared *volumeMemoryMap
	logf   func(string, ...any)
	debug  bool

	mu       sync.Mutex
	clients  map[net.Conn]string // connection -> container
	stopping bool
	idle     chan struct{} // signalled when the last client goes
}

func newVolumeRelay(dial func(ctx context.Context) (io.ReadWriteCloser, error), logf func(string, ...any), debug bool) *volumeRelay {
	return &volumeRelay{dial: dial, logf: logf, debug: debug, clients: map[net.Conn]string{}, idle: make(chan struct{}, 1)}
}

// beginStop marks the relay stopping, unless it serves a container.
func (r *volumeRelay) beginStop() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.clients) > 0 {
		return false
	}
	r.stopping = true
	return true
}

func (r *volumeRelay) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.clients)
}

// closeClients marks the relay stopping and ends every connection.
func (r *volumeRelay) closeClients() {
	r.mu.Lock()
	r.stopping = true
	for c := range r.clients {
		c.Close()
	}
	r.mu.Unlock()
}

// accept takes connections to the pipe until it is closed.
func (r *volumeRelay) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go r.handle(c)
	}
}

func (r *volumeRelay) handle(c net.Conn) {
	c.SetDeadline(time.Now().Add(5 * time.Second))
	req, err := volume.ReadRequest(c)
	c.SetDeadline(time.Time{})
	if err != nil {
		c.Close()
		return
	}
	switch req.Op {
	case volume.OpStatus:
		r.mu.Lock()
		rep := volume.ServerReply{OK: true, PID: os.Getpid(), Clients: len(r.clients), Holder: r.holder}
		for _, id := range r.clients {
			rep.Containers = append(rep.Containers, id)
		}
		r.mu.Unlock()
		volume.WriteReply(c, rep)
		c.Close()
	case volume.OpStop:
		if r.stops == nil {
			volume.WriteReply(c, volume.ServerReply{Error: "container " + r.holder + " serves the volume, as it has the volume's disk"})
			c.Close()
			return
		}
		r.stops <- c
	case volume.OpConnect:
		r.connect(c, req, "")
	case volume.OpResume:
		if r.holder != "" || req.Session == "" {
			// A container's guest takes up no session handed on: one
			// handed on goes to the volume's own server, which starts
			// once the container has let go of the disk.
			volume.WriteReply(c, volume.ServerReply{Busy: true})
			c.Close()
			return
		}
		r.connect(c, req, req.Session)
	default:
		volume.WriteReply(c, volume.ServerReply{Error: "unknown op " + strconv.Quote(req.Op)})
		c.Close()
	}
}

// connect carries a container's FUSE frames to the guest, and the replies
// back, until either side ends: a session of its own, or the session
// resume, handed on to this guest.
//
// A guest handing a session on stops reading, and sends its last replies,
// then a note saying where the session went, then ends the connection:
// the frames that cannot reach it are dropped, for the container's side
// sends them again, and its replies go on to the container until it ends.
//
// If the two can share memory, the frames go through that, and what this
// carries is the bytes each side wakes the other with.
func (r *volumeRelay) connect(c net.Conn, req volume.ServerRequest, resume string) {
	id := req.Container
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		volume.WriteReply(c, volume.ServerReply{Busy: true})
		c.Close()
		return
	}
	r.clients[c] = id
	r.mu.Unlock()
	defer func() {
		c.Close()
		r.mu.Lock()
		delete(r.clients, c)
		last := len(r.clients) == 0
		r.mu.Unlock()
		if last {
			select {
			case r.idle <- struct{}{}:
			default:
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	gc, err := r.dial(ctx)
	cancel()
	if err != nil {
		r.logf("connecting container %s to the guest: %v", id, err)
		volume.WriteReply(c, volume.ServerReply{Error: err.Error()})
		return
	}
	defer gc.Close()
	rep := volume.ServerReply{OK: true}
	if r.shared != nil && req.Memory == volume.MemoryVersion {
		if rep.Memory, err = r.shared.give(c); err != nil {
			r.logf("container %s's requests go through a pipe: %v", id, err)
		}
	}
	hello, _ := json.Marshal(guestspec.SessionHello{Resume: resume, Memory: rep.Memory != nil})
	if _, err = gc.Write(append(hello, '\n')); err != nil {
		r.logf("connecting container %s to the guest: %v", id, err)
		rep.OK, rep.Error = false, err.Error()
		volume.WriteReply(c, rep)
		return
	}
	if err := volume.WriteReply(c, rep); err != nil {
		return
	}
	how := "a pipe"
	if rep.Memory != nil {
		var m guestspec.SessionMemory
		if err := readJSONLine(gc, &m); err != nil {
			r.logf("container %s: the guest gave its session no memory: %v", id, err)
			return
		}
		if m.Error != "" {
			r.logf("container %s's requests go through a pipe: %s", id, m.Error)
		}
		if m.Size > 0 {
			how = "shared memory"
		}
		line, _ := json.Marshal(volume.MemoryPart{Offset: m.Offset, Size: m.Size})
		if _, err := c.Write(append(line, '\n')); err != nil {
			return
		}
	}
	if r.debug {
		r.logf("container %s connected, through %s", id, how)
	}
	done := make(chan struct{}, 2)
	var fromPipe, toGuest io.Reader = c, gc
	var toPipe, intoGuest io.Writer = c, gc
	if fuse.Tracing {
		fromPipe, toGuest = tracedReader{c, fuse.TraceSrvPipeRead}, tracedReader{gc, fuse.TraceSrvRxRead}
		toPipe, intoGuest = tracedWriter{c, fuse.TraceSrvPipeWritten}, tracedWriter{gc, fuse.TraceSrvVsockWritten}
	}
	go func() {
		// Until the container goes, which ends the session.
		w := &noteFail{Writer: intoGuest}
		io.CopyBuffer(w, fromPipe, make([]byte, frameSplice))
		if w.failed {
			// The guest reads no more: drop what comes, until the
			// container's side, told by the guest, goes.
			io.Copy(io.Discard, fromPipe)
		}
		gc.Close()
		done <- struct{}{}
	}()
	go func() {
		// Until the guest ends the connection.
		io.CopyBuffer(toPipe, toGuest, make([]byte, frameSplice))
		c.Close()
		done <- struct{}{}
	}()
	<-done
	<-done
	fuse.TraceFlush()
	if r.debug {
		r.logf("container %s disconnected", id)
	}
}
