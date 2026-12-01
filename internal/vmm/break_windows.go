//go:build windows

package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/virtio"
)

const (
	// volumeCache is how long a server lets containers cache what it gives
	// them of a shared volume, recalling it before another container's
	// change: RUNWHP_VOLUME_CACHE_MS overrides it, and 0 lets them cache
	// nothing, as before.
	volumeCache = time.Second
	// volumeCacheMargin is how much longer the server takes what it lets a
	// container cache to last, for the time a reply takes to reach the
	// container's kernel: RUNWHP_VOLUME_MARGIN_MS overrides it.
	volumeCacheMargin = 50 * time.Millisecond
)

func envMillis(name string, def time.Duration) time.Duration {
	if v, ok := os.LookupEnv(name); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Millisecond
		}
	}
	return def
}

// breakRelay passes the recalls the shared volumes' servers send to the
// guest's init, on guestspec.BreakPort, and init's answers back.
type breakRelay struct {
	vsock *virtio.Vsock
	fwds  map[int]*fuse.Forwarder
	logf  func(string, ...any)
	ready chan struct{}
	once  sync.Once
	queue chan guestspec.BreakRelay
}

func newBreakRelay(vsock *virtio.Vsock, fwds map[int]*fuse.Forwarder, logf func(string, ...any)) *breakRelay {
	r := &breakRelay{vsock: vsock, fwds: fwds, logf: logf, ready: make(chan struct{}),
		queue: make(chan guestspec.BreakRelay, 1024)}
	for i, f := range fwds {
		f.SetBreaks(func(batch []byte) { r.post(i, batch) })
	}
	return r
}

// listening says init listens now.
func (r *breakRelay) listening() { r.once.Do(func() { close(r.ready) }) }

// post queues a batch from volume i's server. It is called on the stream's
// reading goroutine, so does not wait: a batch the queue has no room for is
// dropped, and its server waits out the leases it recalls.
func (r *breakRelay) post(i int, batch []byte) {
	select {
	case r.queue <- guestspec.BreakRelay{Vol: i, Batch: batch}:
	default:
	}
}

// run passes batches to init and its answers back until ctx is done.
func (r *breakRelay) run(ctx context.Context) {
	select {
	case <-r.ready:
	case <-ctx.Done():
		return
	}
	conn, err := r.dial(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.logf("the container will cache nothing of its shared volumes: %v", err)
		}
		r.drop(ctx)
		return
	}
	defer conn.Close()
	go func() {
		br := bufio.NewReader(conn)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var d guestspec.BreakDone
			if json.Unmarshal(line, &d) != nil {
				continue
			}
			if f := r.fwds[d.Vol]; f != nil {
				f.SendNote(d.Ack)
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-r.queue:
			line, _ := json.Marshal(b)
			if _, err := conn.Write(append(line, '\n')); err != nil {
				if ctx.Err() == nil {
					r.logf("sending recalls to the container's init: %v", err)
				}
				r.drop(ctx)
				return
			}
		}
	}
}

// drop throws away what comes until ctx is done, once init cannot be told.
func (r *breakRelay) drop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.queue:
		}
	}
}

func (r *breakRelay) dial(ctx context.Context) (*virtio.VsockConn, error) {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		c, err := r.vsock.Dial(dctx, guestspec.BreakPort)
		if err == nil {
			context.AfterFunc(ctx, func() { c.Close() })
			return c, nil
		}
		select {
		case <-dctx.Done():
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}
