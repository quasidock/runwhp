//go:build windows

package vmm

import (
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/volume"
)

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
	logf  func(string, ...any)
	debug bool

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
		r.connect(c, req.Container)
	default:
		volume.WriteReply(c, volume.ServerReply{Error: "unknown op " + strconv.Quote(req.Op)})
		c.Close()
	}
}

// connect carries a container's FUSE frames to the guest, and the replies
// back, until either side ends.
func (r *volumeRelay) connect(c net.Conn, id string) {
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
	if err := volume.WriteReply(c, volume.ServerReply{OK: true}); err != nil {
		return
	}
	if r.debug {
		r.logf("container %s connected", id)
	}
	done := make(chan struct{}, 2)
	var fromPipe, toGuest io.Reader = c, gc
	var toPipe, intoGuest io.Writer = c, gc
	if fuse.Tracing {
		fromPipe, toGuest = tracedReader{c, fuse.TraceSrvPipeRead}, tracedReader{gc, fuse.TraceSrvRxRead}
		toPipe, intoGuest = tracedWriter{c, fuse.TraceSrvPipeWritten}, tracedWriter{gc, fuse.TraceSrvVsockWritten}
	}
	go func() {
		io.CopyBuffer(intoGuest, fromPipe, make([]byte, frameSplice))
		done <- struct{}{}
	}()
	go func() {
		io.CopyBuffer(toPipe, toGuest, make([]byte, frameSplice))
		done <- struct{}{}
	}()
	<-done
	fuse.TraceFlush()
	if r.debug {
		r.logf("container %s disconnected", id)
	}
}
