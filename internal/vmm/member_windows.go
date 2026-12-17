//go:build windows

package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/vm"
)

// A container made with --network container:NAME runs in the guest of the
// container it names, its host, as a member: its runwhp boots no VM, but
// asks the host's runwhp to run it there (see memberhost_windows.go), and
// then talks to its member init through the host's pipe, as it would to its
// own init through a console port.

// joinOpts says how joinContainer joins a host.
type joinOpts struct {
	store *container.Store
	// id is the member's ID.
	id string
	// waitHost waits for the host to run, as a member starting again does,
	// rather than failing at once.
	waitHost bool
}

// hostDown is the error of a member whose host does not run: Docker's
// words, kind to container.ErrNotRunning.
type hostDown struct{ error }

func (e hostDown) Unwrap() error { return e.error }

// errWaitStopped ends a member's boot that was stopped while it waited for
// its host: it never ran, and ends as it last ended.
var errWaitStopped = errors.New("stopped while it waited for the container whose network it shares")

// isHostDown reports whether err says the member's host does not run.
func isHostDown(err error) bool {
	var h hostDown
	return errors.As(err, &h)
}

// joinContainer runs the container cfg configures in its host's guest, until
// it stops, and returns its exit code, as bootContainer does with a guest of
// its own.
func joinContainer(ctx context.Context, root string, cfg *container.Config, jo joinOpts, proxy *SignalProxy, bio BootIO, hooks bootHooks, logf func(string, ...any), start time.Time) (int, error) {
	const fail = guestspec.ExitRuntime
	hostID, _ := cfg.NetworkContainer()
	req := container.Request{Op: container.OpJoin, Join: &container.JoinRequest{Member: jo.id, WaitStart: hooks.waitStart, Trace: boottrace.On}}
	if cfg.TTY {
		if bio.Terminal {
			req.Join.Rows, req.Join.Cols, _ = TerminalSize(os.Stdout)
		} else {
			req.Join.Rows, req.Join.Cols = DetachedRows, DetachedCols
		}
	}
	done := boottrace.Span("join host")
	jc, jr, reply, err := dialHost(ctx, root, hostID, req, jo)
	done()
	if err != nil {
		if errors.Is(err, errWaitStopped) {
			return fail, err
		}
		if ctx.Err() != nil {
			return 130, ctx.Err()
		}
		return fail, err
	}
	defer jc.Close()
	logf("%4d ms  joined container %s's guest as member %d", time.Since(start).Milliseconds(), shortID(hostID), reply.Index)
	g := &joinedGuest{root: root, host: hostID, index: reply.Index, grows: reply.Grows}

	// The streams, in the order the member init takes them.
	var stdin io.Reader
	if cfg.Stdin {
		stdin = bio.Stdin
		if stdin == nil {
			stdin = strings.NewReader("")
		}
	}
	stdout, stderr := bio.Stdout, bio.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	guest, top := newGuestStats(proxy), newGuestTop(proxy)
	freezer, limiter := newGuestFreezer(proxy), newGuestLimiter(proxy)
	status := &eventWriter{onReady: hooks.ready, onStarted: hooks.started, onEnded: hooks.ended, onStats: guest.deliver, onTop: top.deliver, onFreeze: freezer.deliver, onLimits: limiter.deliver}
	final := make(chan struct{})
	var finalOnce sync.Once
	status.onFinal = func() { finalOnce.Do(func() { close(final) }) }

	names := []string{guestspec.PortControl, guestspec.PortStdout, guestspec.PortStderr}
	if cfg.Stdin {
		names = append(names, guestspec.PortStdin)
	}
	conns := map[string]GuestConn{}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for _, name := range names {
		c, err := g.dialStream(ctx, name)
		if err != nil {
			return fail, fmt.Errorf("opening the container's %s in its host's guest: %w", name, err)
		}
		conns[name] = c
	}
	// The control stream: what the proxy queues goes to the member init,
	// and its events come back.
	proxy.remote.Store(true)
	defer proxy.remote.Store(false)
	ctl := conns[guestspec.PortControl]
	go io.Copy(ctl, proxy.queue)
	var outputs sync.WaitGroup
	copyOut := func(w io.Writer, r io.Reader) {
		outputs.Add(1)
		go func() {
			defer outputs.Done()
			copyOutput(w, r)
		}()
	}
	copyOut(status, ctl)
	copyOut(stdout, conns[guestspec.PortStdout])
	copyOut(stderr, conns[guestspec.PortStderr])
	if c := conns[guestspec.PortStdin]; c != nil {
		go func() {
			io.Copy(c, stdin)
			c.CloseWrite()
		}()
	}

	handles := &vmHandles{probe: &vm.Probe{}, guest: guest, top: top, freezer: freezer, limiter: limiter, logf: logf, cpus: cfg.CPUs, directVolumes: reply.DirectVolumes, joined: g}
	if hooks.attached != nil {
		hooks.attached(handles)
	}
	var term *ConsoleState
	if cfg.TTY && bio.Terminal {
		term, err = SetupConsole(cfg.Stdin, IsTerminal(os.Stdout))
		if err != nil {
			return fail, fmt.Errorf("setting up the console: %w", err)
		}
		defer term.Restore()
		sized := make(chan struct{})
		defer close(sized)
		go watchSize(sized, req.Join.Rows, req.Join.Cols, proxy.queue)
	}

	// The member has left once the host's runwhp says so, or its pipe
	// closes. As the container is stopped by force, a line on the join's
	// connection has the host's runwhp end the member.
	left := make(chan container.JoinEvent, 1)
	go func() {
		var ev container.JoinEvent
		line, err := jr.ReadBytes('\n')
		if err != nil || json.Unmarshal(line, &ev) != nil || !ev.Left {
			ev = container.JoinEvent{Left: true, Reason: "the container it shares a network with stopped"}
		}
		left <- ev
	}()
	var ev container.JoinEvent
	select {
	case ev = <-left:
	case <-ctx.Done():
		jc.Write([]byte("end\n"))
		select {
		case ev = <-left:
		case <-time.After(MemberWait + 5*time.Second):
			jc.Close()
			ev = <-left
		}
	}
	term.Restore()
	if hooks.stopped != nil {
		hooks.stopped()
	}
	// What the member init sent before it ended is on its way: its streams
	// end as it does.
	outputsDone := make(chan struct{})
	go func() {
		outputs.Wait()
		close(outputsDone)
	}()
	select {
	case <-outputsDone:
	case <-time.After(2 * time.Second):
		logf("the container's output is still open 2 s after it left its host's guest")
	}
	select {
	case <-final:
	default:
	}
	if ctx.Err() != nil {
		return 130, ctx.Err()
	}
	st, ok := status.get()
	if ev.Reason != "" || !ok {
		// It was killed with its host's container, as Docker's would be
		// with SIGKILL, whatever its init said as it went.
		if ev.Reason != "" {
			logf("%s", ev.Reason)
		}
		if ok && st.Error != "" {
			logf("as it ended: %s", st.Error)
		}
		return guestspec.ExitSignalBase + 9, nil
	}
	if st.Error != "" {
		return st.Exit, errors.New(st.Error)
	}
	return st.Exit, nil
}

// memberStats reports what a member uses: its member init's cgroup's
// processor time, memory and tasks, its disks' bytes, and the bytes of the
// network it shares, as its host's runwhp has them.
func (s *Supervisor) memberStats(h *vmHandles) container.Reply {
	st := &container.Stats{Time: time.Now(), CPUs: h.cpus, MemLimit: s.rec.Config.Memory}
	if m, err := h.joined.member(container.MemberRequest{}); err == nil {
		st.CPUs, st.NetRx, st.NetTx, st.BlockRead, st.BlockWrite = m.CPUs, m.NetRx, m.NetTx, m.BlockRead, m.BlockWrite
		// Without a limit of its own it shares its host's.
		if st.MemLimit == 0 {
			st.MemLimit = m.HostMemory
		}
	}
	st.Guest = h.guest.get(time.Second)
	if g := st.Guest; g != nil {
		st.CPUTime = time.Duration(g.CPUTime) * time.Microsecond
		if st.MemLimit == 0 {
			st.MemLimit = g.MemTotal
		}
	}
	return container.Reply{OK: true, Stats: st}
}

// dialHost sends req, an OpJoin, to the host's runwhp, and returns the
// join's connection, what is buffered of it, and the reply. With
// jo.waitHost it waits for the host to run.
func dialHost(ctx context.Context, root, hostID string, req container.Request, jo joinOpts) (net.Conn, *bufio.Reader, *container.JoinReply, error) {
	delay := 200 * time.Millisecond
	lostTries := 0
	for {
		lost := false // the host's runwhp went away as it was asked
		conn, err := container.Dial(ctx, root, hostID)
		if err == nil {
			var rep container.Reply
			var r *bufio.Reader
			rep, r, err = container.Exchange(conn, req)
			if err == nil && rep.OK && rep.Join != nil {
				return conn, r, rep.Join, nil
			}
			conn.Close()
			if err == nil {
				err = container.ReplyError(rep)
			} else {
				lost = true
			}
		}
		// A host's runwhp that ends as it is asked, as one stopped or
		// removed does, is asked again: then it has no runwhp, and its
		// record says why.
		if lost && jo.waitHost && lostTries < 5 {
			lostTries++
			select {
			case <-ctx.Done():
				return nil, nil, nil, errWaitStopped
			case <-time.After(delay):
			}
			continue
		}
		if errors.Is(err, container.ErrNoRunwhp) {
			err = hostState(jo.store, hostID)
		}
		if errors.Is(err, container.ErrNotRunning) {
			err = hostDown{err}
		}
		if !jo.waitHost || !isHostDown(err) {
			return nil, nil, nil, err
		}
		// A host that is no more will not run again. Removed since its
		// record was read, as a delete -f stops it and then removes it,
		// it is said to be gone, not stopped.
		if hostRemoved(jo.store, hostID) {
			return nil, nil, nil, hostDown{container.HostGone(hostID)}
		}
		select {
		case <-ctx.Done():
			return nil, nil, nil, errWaitStopped
		case <-time.After(delay):
		}
		delay = min(2*delay, time.Second)
	}
}

// hostRemoved reports whether the host's record is gone from store.
func hostRemoved(store *container.Store, hostID string) bool {
	if store == nil {
		return true
	}
	_, err := store.Get(hostID)
	return err != nil
}

// hostState is the error of a member whose host has no runwhp: it is not
// running, or is no more.
func hostState(store *container.Store, hostID string) error {
	if store == nil {
		return container.HostGone(hostID)
	}
	rec, err := store.Get(hostID)
	if err != nil {
		return container.HostGone(hostID)
	}
	name := rec.Name
	if name == "" {
		name = rec.Short()
	}
	return container.HostNotRunning(name, container.DockerStatus(rec.State.Status))
}

// joinedGuest is a member's way to its member init: through the host's
// runwhp's pipe.
type joinedGuest struct {
	root, host string
	index      int
	// grows says the guest grows: the member's memory can change.
	grows bool
}

// member sends the host's runwhp an OpMember for the member.
func (g *joinedGuest) member(m container.MemberRequest) (*container.MemberReply, error) {
	m.Index = g.index
	ctx, cancel := context.WithTimeout(context.Background(), MemberWait)
	defer cancel()
	rep, err := container.Ask(ctx, g.root, g.host, container.Request{Op: container.OpMember, Member: &m})
	if err == nil {
		err = container.ReplyError(rep)
	}
	if err == nil && rep.Member == nil {
		err = errors.New("the host's runwhp did not answer for the member")
	}
	if err != nil {
		return nil, err
	}
	return rep.Member, nil
}

// dial connects to the member init's server on port p of its, as
// OpConnect carries it through the host's runwhp.
func (g *joinedGuest) dial(ctx context.Context, p uint32) (GuestConn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := container.Dial(ctx, g.root, g.host)
	if errors.Is(err, container.ErrNoRunwhp) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, err
	}
	rep, r, err := container.Exchange(conn, container.Request{Op: container.OpConnect, Port: guestspec.MemberPort(g.index, p)})
	if err == nil {
		err = container.ReplyError(rep)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &pipeGuestConn{Conn: conn, r: r}, nil
}

// dialStream opens the member's stream name.
func (g *joinedGuest) dialStream(ctx context.Context, name string) (GuestConn, error) {
	c, err := g.dial(ctx, guestspec.StreamPort)
	if err != nil {
		return nil, err
	}
	hello, _ := json.Marshal(guestspec.StreamHello{Stream: name})
	if _, err := c.Write(append(hello, '\n')); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// pipeGuestConn is a connection to a member init's server through the
// host's runwhp. Its pipe has no half close: CloseWrite closes it, which
// the host's runwhp passes on as the end of what the host sends. Nothing
// that reads through a pipe closes its writing first and reads on after.
type pipeGuestConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *pipeGuestConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *pipeGuestConn) CloseWrite() error          { return c.Conn.Close() }
