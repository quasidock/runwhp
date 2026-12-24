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
)

// watchEnabled reports whether a container is told of the changes made
// elsewhere to its files, the host's to its bind mounts and other
// containers' to its shared volumes, which init replays for the container's
// watchers to see: unless RUNWHP_WATCH is 0.
func watchEnabled() bool { return os.Getenv("RUNWHP_WATCH") != "0" }

// watchPendingMax caps the changes waiting for init; more are dropped.
const watchPendingMax = 1 << 17

// guestWatch carries the changes made elsewhere to a container's files to
// its init, a batch at a time, once init listens on guestspec.WatchPort.
type guestWatch struct {
	port  func(ctx context.Context, port uint32) (GuestConn, error) // connects to init's port
	logf  func(string, ...any)
	seen  func()        // if set, called as changes are seen, before init is told
	ready chan struct{} // closed once init listens, as the guest has said it is ready or started
	once  sync.Once

	mu       sync.Mutex
	pending  []guestspec.WatchChange
	wake     chan struct{}
	dropped  int
	volumes  int // changes from shared volumes
	replayed int
	skipped  int
}

func newGuestWatch(port func(ctx context.Context, port uint32) (GuestConn, error), logf func(string, ...any)) *guestWatch {
	return &guestWatch{port: port, logf: logf, ready: make(chan struct{}), wake: make(chan struct{}, 1)}
}

// follow has the watch start as init says it is ready or has started the
// container's process, runs it on fss, and returns what ends it.
func (w *guestWatch) follow(ctx context.Context, status *eventWriter, fss []*hostfs.FS) (stop func()) {
	ready, started := status.onReady, status.onStarted
	status.onReady = func() {
		w.listening()
		if ready != nil {
			ready()
		}
	}
	status.onStarted = func(pid int) {
		w.listening()
		if started != nil {
			started(pid)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.run(ctx, fss)
	}()
	return func() {
		cancel()
		<-done
	}
}

// listening is called when init says it is ready or has started the
// container's process: by then it listens.
func (w *guestWatch) listening() { w.once.Do(func() { close(w.ready) }) }

// post queues changes for init. It does not wait.
func (w *guestWatch) post(cs []guestspec.WatchChange) {
	if len(cs) == 0 {
		return
	}
	if w.seen != nil {
		w.seen()
	}
	w.mu.Lock()
	room := watchPendingMax - len(w.pending)
	if len(cs) > room {
		w.dropped += len(cs) - max(room, 0)
		cs = cs[:max(room, 0)]
	}
	w.pending = append(w.pending, cs...)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// postVolume queues a shared volume's server's note: the changes other
// containers made to the volume Spec.Mounts mounts at index i.
func (w *guestWatch) postVolume(i int, note []byte) {
	var cs []guestspec.WatchChange
	if err := json.Unmarshal(note, &cs); err != nil {
		w.logf("a shared volume's server sent a note runwhp cannot read: %v", err)
		return
	}
	for j := range cs {
		cs[j].Volume = &i
		cs[j].Share, cs[j].Delegated = 0, false
	}
	w.mu.Lock()
	w.volumes += len(cs)
	w.mu.Unlock()
	w.post(cs)
}

// run watches fss, and sends init what they and the shared volumes' servers
// report, until ctx is done; it returns once each watch has ended.
func (w *guestWatch) run(ctx context.Context, fss []*hostfs.FS) {
	var wg sync.WaitGroup
	stats := make([]hostfs.WatchStats, len(fss))
	for i, fs := range fss {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stats[i] = fs.Watch(ctx, w.post)
		}()
	}
	w.send(ctx)
	wg.Wait()
	var total hostfs.WatchStats
	for _, s := range stats {
		total.Changes += s.Changes
		total.Own += s.Own
		total.Overflows += s.Overflows
		total.Dropped += s.Dropped
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if total.Changes+total.Own+total.Overflows+w.volumes > 0 {
		w.logf("watched: %d host changes, %d of the guest's own, %d overflows; %d shared volume changes; %d replayed, %d skipped, %d dropped",
			total.Changes, total.Own, total.Overflows, w.volumes, w.replayed, w.skipped, total.Dropped+w.dropped)
	}
}

// send hands init what is pending, a batch at a time, each once init has
// answered the one before, until ctx is done. Changes made before init
// listens wait for it; once the connection fails, changes are dropped.
func (w *guestWatch) send(ctx context.Context) {
	select {
	case <-w.ready:
	case <-ctx.Done():
		return
	}
	var conn GuestConn
	var r *bufio.Reader
	var seq uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		}
		w.mu.Lock()
		cs := w.pending
		w.pending = nil
		w.mu.Unlock()
		if len(cs) == 0 {
			continue
		}
		if conn == nil {
			var err error
			if conn, err = w.dial(ctx); err != nil {
				if ctx.Err() == nil {
					w.logf("changes made elsewhere will not reach the container's watchers: %v", err)
				}
				w.drop(ctx)
				return
			}
			defer conn.Close()
			r = bufio.NewReader(conn)
		}
		seq++
		ack, err := w.batch(conn, r, seq, cs)
		if err != nil {
			if ctx.Err() == nil {
				w.logf("sending changes made elsewhere to the container's init: %v", err)
			}
			w.drop(ctx)
			return
		}
		w.mu.Lock()
		w.replayed += ack.Replayed
		w.skipped += ack.Skipped
		for _, e := range ack.Errors {
			w.logf("replaying a change made elsewhere: %s", e)
		}
		w.mu.Unlock()
	}
}

func (w *guestWatch) batch(conn GuestConn, r *bufio.Reader, seq uint64, cs []guestspec.WatchChange) (guestspec.WatchAck, error) {
	var ack guestspec.WatchAck
	b, err := json.Marshal(guestspec.WatchBatch{Seq: seq, Changes: cs})
	if err != nil {
		return ack, err
	}
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return ack, err
	}
	if err := guestspec.ReadMessage(r, &ack); err != nil {
		return ack, err
	}
	if ack.Seq != seq {
		return ack, fmt.Errorf("init answered batch %d for %d", ack.Seq, seq)
	}
	return ack, nil
}

// drop throws away what comes until ctx is done, once init cannot be told.
func (w *guestWatch) drop(ctx context.Context) {
	for {
		w.mu.Lock()
		w.dropped += len(w.pending)
		w.pending = nil
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		}
	}
}

// dial connects to init, which may take a moment to listen once it has
// said it is ready. The connection is closed as ctx ends, so that a batch
// waiting for init's answer then returns.
func (w *guestWatch) dial(ctx context.Context) (GuestConn, error) {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		c, err := w.port(dctx, guestspec.WatchPort)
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
