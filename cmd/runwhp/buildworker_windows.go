package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/selfexe"
	"github.com/quasidock/runwhp/internal/vmm"
	"github.com/quasidock/runwhp/internal/winpipe"
)

// A build worker is a runwhp that boots a build's guests beside the
// build's own process, as a process runs one guest at a time: `runwhp
// __build-worker` boots, runs and closes one guest at a time, as the build
// asks on its stdin, and connects each connection to its pipe to the
// guest's root server. The build keeps everything else: the cache, the
// store's layers, and what it puts into the guest and reads out.
//
// The build writes requests, and the worker writes the process's output
// and each request's result, as frames (container.WriteFrame).
const (
	workerRequest = 1 // build to worker: a workerReq
	workerStdout  = 1 // worker to build: the process's output
	workerStderr  = 2
	workerResult  = 3 // worker to build: a workerRes
)

type workerReq struct {
	// Op is boot, run, close, or cancel, which ends the request under
	// way.
	Op       string            `json:"op"`
	Config   *container.Config `json:"config,omitempty"`
	Process  bool              `json:"process,omitempty"`
	Writable bool              `json:"writable,omitempty"`
	// Keep, with close, are the layers of the image that the step's root is
	// that of: see vmm.Guest.Keep.
	Keep []string `json:"keep,omitempty"`
}

type workerRes struct {
	OK    bool   `json:"ok,omitempty"`
	Code  int    `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// frameOut writes frames, one at a time.
type frameOut struct {
	mu sync.Mutex
	w  io.Writer
}

func (f *frameOut) write(kind byte, p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return container.WriteFrame(f.w, kind, p)
}

func (f *frameOut) result(r workerRes) error {
	data, _ := json.Marshal(r)
	return f.write(workerResult, data)
}

// kindWriter writes its bytes as frames of one kind.
type kindWriter struct {
	f    *frameOut
	kind byte
}

func (k kindWriter) Write(p []byte) (int, error) {
	if err := k.f.write(k.kind, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// cmdBuildWorker is `runwhp __build-worker --root ROOT --pipe NAME`.
func cmdBuildWorker(args []string) int {
	fs := flag.NewFlagSet("__build-worker", flag.ContinueOnError)
	root := fs.String("root", "", "the store")
	pipe := fs.String("pipe", "", "the pipe to serve the guest's root on")
	if err := parseFlags(fs, args); err != nil || *root == "" || *pipe == "" {
		fmt.Fprintln(os.Stderr, "runwhp __build-worker: --root and --pipe are needed")
		return 2
	}
	out := &frameOut{w: os.Stdout}
	sddl, err := container.PipeSecurity()
	if err == nil {
		var l *winpipe.Listener
		if l, err = winpipe.Listen(*pipe, sddl, 256<<10); err == nil {
			defer l.Close()
			w := &buildWorker{root: *root, out: out}
			go w.accept(l)
			out.result(workerRes{OK: true})
			return w.serve(os.Stdin)
		}
	}
	out.result(workerRes{Error: err.Error()})
	return 1
}

// buildWorker is the worker's state: its one guest, if booted.
type buildWorker struct {
	root string
	out  *frameOut

	mu     sync.Mutex
	g      *vmm.Guest
	cancel context.CancelFunc // ends the request under way
}

func (w *buildWorker) guest() *vmm.Guest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.g
}

// serve answers the requests on in until it closes, as the build ends or
// dies, and then stops the guest.
func (w *buildWorker) serve(in io.Reader) int {
	reqs := make(chan workerReq)
	go func() {
		defer close(reqs)
		for {
			kind, p, err := container.ReadFrame(in)
			if err != nil {
				return
			}
			var r workerReq
			if kind != workerRequest || json.Unmarshal(p, &r) != nil {
				continue
			}
			if r.Op == "cancel" {
				w.mu.Lock()
				if w.cancel != nil {
					w.cancel()
				}
				w.mu.Unlock()
				continue
			}
			reqs <- r
		}
	}()
	for r := range reqs {
		ctx, cancel := context.WithCancel(context.Background())
		w.mu.Lock()
		w.cancel = cancel
		w.mu.Unlock()
		res := w.do(ctx, r)
		w.mu.Lock()
		w.cancel = nil
		w.mu.Unlock()
		cancel()
		if err := w.out.result(res); err != nil {
			break
		}
	}
	if g := w.guest(); g != nil {
		g.Close()
	}
	return 0
}

func (w *buildWorker) do(ctx context.Context, r workerReq) workerRes {
	fail := func(err error) workerRes { return workerRes{Error: err.Error()} }
	switch r.Op {
	case "boot":
		if w.guest() != nil {
			return fail(errors.New("the worker's guest is still up"))
		}
		if r.Config == nil {
			return fail(errors.New("no config to boot"))
		}
		bio := vmm.BootIO{Stdout: kindWriter{w.out, workerStdout}, Stderr: kindWriter{w.out, workerStderr}}
		g, err := vmm.BootStep(ctx, w.root, vmm.Step{Config: r.Config, Process: r.Process, Writable: r.Writable, IO: bio})
		if err != nil {
			return fail(err)
		}
		w.mu.Lock()
		w.g = g
		w.mu.Unlock()
		return workerRes{OK: true}
	case "run":
		g := w.guest()
		if g == nil {
			return fail(errors.New("no guest to run"))
		}
		code, err := g.Run(ctx)
		if err != nil {
			return workerRes{Code: code, Error: err.Error()}
		}
		return workerRes{OK: true, Code: code}
	case "close":
		w.mu.Lock()
		g := w.g
		w.g = nil
		w.mu.Unlock()
		if g != nil {
			if r.Keep != nil {
				g.Keep(r.Keep)
			}
			g.Close()
		}
		return workerRes{OK: true}
	}
	return fail(fmt.Errorf("unknown request %q", r.Op))
}

// accept connects each connection to the pipe to the guest's root server.
func (w *buildWorker) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go w.relay(c)
	}
}

func (w *buildWorker) relay(c net.Conn) {
	defer c.Close()
	g := w.guest()
	if g == nil {
		return
	}
	vc, err := g.Dial(context.Background())
	if err != nil {
		return
	}
	defer vc.Close()
	go func() {
		io.Copy(vc, c)
		if cw, ok := vc.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
	}()
	io.Copy(c, vc)
}

// workerHost is the build's side of a build worker.
type workerHost struct {
	cmd  *exec.Cmd
	job  windows.Handle
	in   io.WriteCloser
	pipe string

	mu      sync.Mutex // one request at a time
	results chan workerRes
	dead    chan struct{} // closed once the worker's output ends
	out     atomic.Pointer[vmm.BootIO]
}

// spawnBuildWorker starts a build worker on the store at root.
func spawnBuildWorker(ctx context.Context, root string) (build.GuestHost, error) {
	// runwhp-compose.exe builds too; the worker is runwhp.exe, which
	// starts faster.
	exe, err := selfexe.File("runwhp.exe")
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var b [8]byte
	rand.Read(b[:])
	pipe := `\\.\pipe\runwhp-build-` + hex.EncodeToString(b[:])
	cmd := exec.Command(exe, "__build-worker", "--root", abs, "--pipe", pipe)
	cmd.Dir = abs
	cmd.Stderr = os.Stderr
	// Without a console of its own, Windows makes none, and Ctrl+C
	// reaches only the build, which ends the worker's guest.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// The worker ends with the build, however it ends.
	job, err := newContainerdJob()
	if err != nil {
		return nil, err
	}
	if err := startInJob(cmd, job); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	h := &workerHost{cmd: cmd, job: job, in: in, pipe: pipe, results: make(chan workerRes, 1), dead: make(chan struct{})}
	go h.read(stdout)
	select {
	case r := <-h.results:
		if r.Error != "" {
			h.Close()
			return nil, errors.New(r.Error)
		}
	case <-h.dead:
		h.Close()
		return nil, errors.New("the worker ended as it started")
	case <-ctx.Done():
		h.Close()
		return nil, ctx.Err()
	}
	return h, nil
}

// read reads the worker's frames: the process's output, and results.
func (h *workerHost) read(r io.Reader) {
	defer close(h.dead)
	for {
		kind, p, err := container.ReadFrame(r)
		if err != nil {
			return
		}
		switch kind {
		case workerStdout, workerStderr:
			if bio := h.out.Load(); bio != nil {
				w := bio.Stdout
				if kind == workerStderr {
					w = bio.Stderr
				}
				if w != nil {
					w.Write(p)
				}
			}
		case workerResult:
			var res workerRes
			if json.Unmarshal(p, &res) == nil {
				h.results <- res
			}
		}
	}
}

func (h *workerHost) send(r workerReq) error {
	data, _ := json.Marshal(r)
	return container.WriteFrame(h.in, workerRequest, data)
}

// request asks the worker r, and returns its result; if ctx ends first,
// it asks the worker to end the request, and waits for that.
func (h *workerHost) request(ctx context.Context, r workerReq) (workerRes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.send(r); err != nil {
		return workerRes{}, fmt.Errorf("the build worker: %w", err)
	}
	for {
		select {
		case res := <-h.results:
			return res, nil
		case <-h.dead:
			return workerRes{}, errors.New("the build worker ended")
		case <-ctx.Done():
			h.send(workerReq{Op: "cancel"})
			ctx = context.Background()
		}
	}
}

// Boot is build.GuestHost's.
func (h *workerHost) Boot(ctx context.Context, s vmm.Step) (build.StepGuest, error) {
	bio := s.IO
	h.out.Store(&bio)
	res, err := h.request(ctx, workerReq{Op: "boot", Config: s.Config, Process: s.Process, Writable: s.Writable})
	if err == nil && !res.OK {
		err = errors.New(res.Error)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return &workerGuest{h: h}, nil
}

// Close is build.GuestHost's: the worker ends as its stdin closes, or with
// its job.
func (h *workerHost) Close() error {
	h.in.Close()
	select {
	case <-h.dead:
	case <-time.After(5 * time.Second):
	}
	windows.CloseHandle(h.job)
	h.cmd.Wait()
	return nil
}

// workerGuest is a guest in a build worker.
type workerGuest struct {
	h    *workerHost
	keep []string
}

func (g *workerGuest) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	return winpipe.Dial(ctx, g.h.pipe)
}

func (g *workerGuest) Run(ctx context.Context) (int, error) {
	res, err := g.h.request(ctx, workerReq{Op: "run"})
	if err != nil {
		return 0, err
	}
	if ctx.Err() != nil {
		return 130, ctx.Err()
	}
	if res.Error != "" {
		return res.Code, errors.New(res.Error)
	}
	return res.Code, nil
}

func (g *workerGuest) Keep(layers []string) { g.keep = layers }

func (g *workerGuest) Close() {
	g.h.request(context.Background(), workerReq{Op: "close", Keep: g.keep})
	g.h.out.Store(nil)
}
