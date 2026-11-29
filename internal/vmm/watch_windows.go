//go:build windows

package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hostfs"
	"github.com/quasidock/runwhp/internal/virtio"
)

// watchEnabled reports whether a container's bind mounts are watched for
// host changes, which init replays for the container's watchers to see:
// unless RUNWHP_WATCH is 0.
func watchEnabled() bool { return os.Getenv("RUNWHP_WATCH") != "0" }

// guestWatch carries the changes the host makes to a container's shares to
// its init, a batch at a time, once init listens on guestspec.WatchPort.
type guestWatch struct {
	vsock *virtio.Vsock
	logf  func(string, ...any)
	ready chan struct{} // closed once init listens, as the guest has said it is ready or started
	once  sync.Once

	mu       sync.Mutex // one batch at a time, from any share group
	conn     *virtio.VsockConn
	r        *bufio.Reader
	failed   bool
	seq      uint64
	replayed int
	skipped  int
}

func newGuestWatch(vsock *virtio.Vsock, logf func(string, ...any)) *guestWatch {
	return &guestWatch{vsock: vsock, logf: logf, ready: make(chan struct{})}
}

// listening is called when init says it is ready or has started the
// container's process: by then it listens.
func (w *guestWatch) listening() { w.once.Do(func() { close(w.ready) }) }

// run watches fss until ctx is done, and returns once each watch has ended.
func (w *guestWatch) run(ctx context.Context, fss []*hostfs.FS) {
	var wg sync.WaitGroup
	stats := make([]hostfs.WatchStats, len(fss))
	for i, fs := range fss {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stats[i] = fs.Watch(ctx, func(cs []guestspec.WatchChange) { w.send(ctx, cs) })
		}()
	}
	wg.Wait()
	w.mu.Lock()
	if w.conn != nil {
		w.conn.Close()
	}
	var total hostfs.WatchStats
	for _, s := range stats {
		total.Changes += s.Changes
		total.Own += s.Own
		total.Overflows += s.Overflows
		total.Dropped += s.Dropped
	}
	if total.Changes+total.Own+total.Overflows > 0 {
		w.logf("watched bind mounts: %d host changes, %d replayed, %d skipped, %d of the guest's own, %d overflows, %d dropped",
			total.Changes, w.replayed, w.skipped, total.Own, total.Overflows, total.Dropped)
	}
	w.mu.Unlock()
}

// send hands init a batch and waits for its answer. Changes made before init
// listens wait for it; once the connection fails, changes are dropped.
func (w *guestWatch) send(ctx context.Context, cs []guestspec.WatchChange) {
	select {
	case <-w.ready:
	case <-ctx.Done():
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed {
		return
	}
	if w.conn == nil {
		if err := w.dial(ctx); err != nil {
			if ctx.Err() == nil {
				w.logf("host changes to bind mounts will not reach the container's watchers: %v", err)
			}
			w.failed = true
			return
		}
	}
	w.seq++
	b, err := json.Marshal(guestspec.WatchBatch{Seq: w.seq, Changes: cs})
	if err == nil {
		_, err = w.conn.Write(append(b, '\n'))
	}
	var ack guestspec.WatchAck
	if err == nil {
		var line []byte
		if line, err = w.r.ReadBytes('\n'); err == nil {
			err = json.Unmarshal(line, &ack)
		}
	}
	if err == nil && ack.Seq != w.seq {
		err = fmt.Errorf("init answered batch %d for %d", ack.Seq, w.seq)
	}
	if err != nil {
		if ctx.Err() == nil {
			w.logf("sending host changes to the container's init: %v", err)
		}
		w.conn.Close()
		w.failed = true
		return
	}
	w.replayed += ack.Replayed
	w.skipped += ack.Skipped
}

// dial connects to init, which may take a moment to listen once it has
// said it is ready. The connection is closed as ctx ends, so that a send
// waiting for init's answer then returns.
func (w *guestWatch) dial(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		c, err := w.vsock.Dial(dctx, guestspec.WatchPort)
		if err == nil {
			w.conn, w.r = c, bufio.NewReader(c)
			context.AfterFunc(ctx, func() { c.Close() })
			return nil
		}
		select {
		case <-dctx.Done():
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
}
