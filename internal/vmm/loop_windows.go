//go:build windows

package vmm

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"time"

	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/layer"
	"github.com/quasidock/runwhp/internal/vm"
	"golang.org/x/sys/windows"
)

// NewSignalProxy makes a container's signal proxy: stop stops its VM, and
// logf takes what the proxy does with --debug.
func NewSignalProxy(stop context.CancelFunc, logf func(string, ...any)) *SignalProxy {
	return &SignalProxy{stop: stop, queue: newControlQueue(), logf: logf}
}

// NewConsoleReader reads keyboard input from the console h; lines says the
// console edits lines itself, without -t.
func NewConsoleReader(h windows.Handle, lines bool) *ConsoleReader {
	return &ConsoleReader{h: h, lines: lines}
}

// PrintConsole prints the last kernel console lines a failed boot left.
func PrintConsole(w io.Writer, lines []string) {
	(&ring{lines: lines}).print(w)
}

// NewLayerServers serves the layers save rebuilds, in order, booting a
// guest for each run of them as it comes to it.
func NewLayerServers(ctx context.Context, root string, layers *layer.Store, order []string, debug bool) *LayerServers {
	return &LayerServers{ctx: ctx, root: root, layers: layers, order: order, debug: debug}
}

// Report is told how the first boot of a container run in the background
// went, once: it is ready, running, or waiting to start again, or it
// failed.
type Report interface {
	OK(status container.Status)
	Fail(err error, code int, console []string)
	// Done says the report was made.
	Done() bool
}

// Background says how RunBackground runs a container.
type Background struct {
	// IO is where the container's streams go. With OpenStdin its input is
	// attached clients' instead, and with StdinOnce it ends with the first
	// of them to end its own.
	IO                   BootIO
	OpenStdin, StdinOnce bool
	// Files are closed before the container is removed.
	Files []io.Closer
	// WaitStart boots the container without starting its process, until
	// it is started.
	WaitStart bool
	// Park has a container that waits to be started stay created, with no
	// VM, when it cannot boot for what another container has: a volume, a
	// published port or an address. Its start then boots it.
	Park bool
	// EndSession has the container stopped as Windows ends this process's
	// session, if it is a user's.
	EndSession bool
	// HandedOver says another runwhp handed the container over, to start
	// it again after RestartAfter.
	HandedOver   bool
	RestartAfter time.Duration
	Backoff      container.Backoff
	Report       Report
	Logf         func(string, ...any)
}

// RunBackground runs the container in this process, and runs it again as
// its restart policy says, each time in a VM of its own on its writable
// layer, until it stops for good.
func (s *Supervisor) RunBackground(o Background) {
	// Once the container has stopped, this process may still be stopping the
	// store's others, for the end of its session.
	defer s.endMu.Lock()
	cfg := s.rec.Config
	s.files, s.endSession = o.Files, o.EndSession
	s.streams(&o.IO, o.OpenStdin, o.StdinOnce)
	s.policy = cfg.Restart
	s.backoff = o.Backoff
	if o.HandedOver {
		// The runwhp that handed the container over exits once this one
		// has it, and the restart's delay goes on here.
		fmt.Fprintf(Diag, "%s taking the container over to start it again in %v, as --restart %s says (restart %d)\n",
			time.Now().Format(time.RFC3339), o.RestartAfter, cfg.Restart, s.restarts)
		s.backoff.Continue(o.RestartAfter)
		o.Report.OK(container.Restarting)
		s.watchSession()
		if !s.waitRestart(o.RestartAfter) {
			s.finish()
			return
		}
	}

	again := false   // booting a created container again, to wait for its start
	toStart := false // which it is about to get
	toReach := false // or a cp, which needs its files now
	for n := 0; ; n++ {
		ctx, cancel := context.WithCancel(context.Background())
		proxy := NewSignalProxy(cancel, o.Logf)
		b := s.beginBoot(proxy)
		if b == nil {
			cancel()
			s.stoppedRestarting()
			break
		}
		bb := o.IO
		switch {
		case s.stdin != nil:
			bb.Stdin = s.stdin.view(b.exited)
		case n > 0:
			bb.Stdin = nil // a file or pipe of input goes to the first run only
		}
		hooks := s.hooks(b, o.WaitStart && n == 0 || again)
		hooks.creating, hooks.reaching = o.Park && hooks.waitStart && !toStart, toReach
		if n == 0 {
			// The runwhp that started this one waits to hear how the first
			// boot went.
			if o.WaitStart {
				hooks.ready = func() {
					s.isReady(b)
					o.Report.OK(container.Created)
				}
			} else {
				hooks.started = func(pid int) {
					s.started(b, pid)
					s.persist()
					o.Report.OK(container.Running)
				}
			}
		}
		bootCfg := s.rec.Config
		var code int
		var err error
		if _, member := bootCfg.NetworkContainer(); member {
			// Started again, it waits for the container whose network it
			// shares, as that may be starting again too.
			jo := joinOpts{store: s.store, id: s.rec.ID, waitHost: n > 0 && !again}
			code, err = joinContainer(ctx, s.root, bootCfg, jo, proxy, bb, hooks, o.Logf, time.Now())
			if jo.waitHost && isHostDown(err) {
				// Its host is no more. As Docker's, it ends as it last
				// ended, with why it cannot start again.
				s.mu.Lock()
				code, b.final = s.state.ExitCode, true
				s.mu.Unlock()
			}
		} else {
			layer := StartLayer(s.rec.RW(), bootCfg.StorageSize, bootCfg.AutoRemove)
			code, err = bootContainer(ctx, s.root, bootCfg, layer, guestOpts{overlapRelease: true}, image.PullNever, proxy, bb, hooks, o.Logf, time.Now())
			layer.Close()
		}
		if o.Park && hooks.waitStart && s.park(b, err) {
			fmt.Fprintf(Diag, "%s the container waits for its start without a VM: %v\n", time.Now().Format(time.RFC3339), err)
			if !o.Report.Done() {
				o.Report.OK(container.Created)
			}
			s.watchSession()
			<-ctx.Done()
			code, err = guestspec.ExitSignalBase+b.parkSignal, nil
		}
		cancel()
		toStart, toReach = b.toStart, b.toReach
		if again = s.reprepared(b); again {
			continue
		}
		if err != nil {
			errorf("%v", err)
		}
		if !o.Report.Done() {
			e := err
			if e == nil {
				e = fmt.Errorf("the container exited with %d before it was ready", code)
			}
			s.mu.Lock()
			console := b.console
			s.mu.Unlock()
			o.Report.Fail(e, code, console)
		}
		restart, delay := s.endBoot(b, code, err)
		if !restart {
			break
		}
		st := s.reply()
		s.mu.Lock()
		count := s.restarts
		s.mu.Unlock()
		fmt.Fprintf(Diag, "%s container exited with %d; starting it again in %v, as --restart %s says (restart %d)\n",
			time.Now().Format(time.RFC3339), st.ExitCode, delay, cfg.Restart, count)
		if cfg.Debug {
			fmt.Fprintf(Diag, "[vmm] %d goroutines\n", runtime.NumGoroutine())
		}
		if !s.waitRestart(delay) {
			break
		}
	}
	s.finish()
	vm.WaitReleased()
}

// Foreground says how RunForeground runs a container.
type Foreground struct {
	// Layer is the writable layer, being opened; RunForeground closes it.
	Layer   *PendingLayer
	Policy  image.Policy
	Proxy   *SignalProxy
	IO      BootIO
	Backoff container.Backoff
	Logf    func(string, ...any)
	Start   time.Time
	// BeforeHandOff, if set, is called before the container is handed
	// over to start again; HandOff starts the runwhp it goes to.
	BeforeHandOff func()
	HandOff       HandOffFunc
	// Early, if set, is the guest made ready while the container was
	// made; RunForeground hands it to the boot.
	Early *EarlyGuest
}

// RunForeground runs the container once in this process, with its input
// this process's, and returns its exit code. If its restart policy says to
// start it again, a runwhp in the background that o.HandOff starts takes it
// over to, and this one returns how it ended.
func (s *Supervisor) RunForeground(ctx context.Context, o Foreground) (int, error) {
	s.streams(&o.IO, false, false) // its input stays this console's
	s.drainStall = attachStall
	s.policy = s.rec.Config.Restart
	s.backoff = o.Backoff
	b := s.beginBoot(o.Proxy)
	var code int
	var err error
	if _, member := s.rec.Config.NetworkContainer(); member {
		code, err = joinContainer(ctx, s.root, s.rec.Config, joinOpts{store: s.store, id: s.rec.ID}, o.Proxy, o.IO, s.hooks(b, false), o.Logf, o.Start)
		if o.Early != nil {
			o.Early.Close()
		}
	} else {
		code, err = bootContainer(ctx, s.root, s.rec.Config, o.Layer, guestOpts{overlapRelease: true, early: o.Early}, o.Policy, o.Proxy, o.IO, s.hooks(b, false), o.Logf, o.Start)
	}
	// What the VM held of the host is freed meanwhile, but before this
	// returns.
	defer vm.WaitReleased()
	done := boottrace.Span("close writable layer")
	if o.Layer != nil {
		o.Layer.Close()
	}
	done()
	done = boottrace.Span("end boot")
	restart, delay := s.endBoot(b, code, err)
	done()
	if restart {
		// As Docker's daemon would, a runwhp in the background starts it
		// again, and this one exits with how it ended.
		if o.BeforeHandOff != nil {
			o.BeforeHandOff()
		}
		herr := s.handOff(ctx, delay, o.HandOff)
		if herr == nil {
			s.draining.Wait()
			return code, err
		}
		errorf("could not hand container %s over to start it again: %v", s.rec.Short(), herr)
		s.stoppedRestarting()
	}
	done = boottrace.Span("finish")
	s.finish()
	done()
	return code, err
}
