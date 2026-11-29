//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	winio "github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
)

// While the store's daemon runs, the runwhps that run containers in the
// background, and the Engine API's, are started by the daemon, not by the
// command that wants them: they are then in the daemon's logon session,
// which a logoff does not end when it is a scheduled task's, and out of
// the caller's job. The caller makes their handles the daemon's first, and
// the daemon has them inherited and closes its own.

// daemonChildEnv marks the processes the daemon starts: what they start in
// the background they start themselves, being where the daemon would.
const daemonChildEnv = "RUNWHP_DAEMON_CHILD"

// spawnRequest asks the daemon to start a runwhp. Handles are the
// daemon's, made so by the caller.
type spawnRequest struct {
	Exe  string   `json:"exe"`
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
	// Stdin, Stdout and Stderr are the process's standard handles; 0 is
	// none.
	Stdin   uint64   `json:"stdin,omitempty"`
	Stdout  uint64   `json:"stdout,omitempty"`
	Stderr  uint64   `json:"stderr,omitempty"`
	Inherit []uint64 `json:"inherit,omitempty"`
}

type spawnReply struct {
	Pid   int    `json:"pid,omitempty"`
	Error string `json:"error,omitempty"`
}

// bgCommand is a runwhp to start in the background: args, given the
// values its inherited handles have in it, and the handles.
type bgCommand struct {
	exe                   string
	args                  func(handles []uint64) []string
	env                   []string
	dir                   string
	stdin, stdout, stderr *os.File
	inherit               []windows.Handle
}

// bgProcess is a runwhp started in the background.
type bgProcess struct {
	p *os.Process
	// viaDaemon says the daemon started it, which waits for it, rather
	// than this process.
	viaDaemon bool
}

// wait waits for it to end, and says how it did.
func (b *bgProcess) wait() error {
	st, err := b.p.Wait()
	if err != nil {
		return err
	}
	if !st.Success() {
		return fmt.Errorf("exit status %d", st.ExitCode())
	}
	return nil
}

// daemonHandle is a handle to the store's daemon's process, to make
// handles its own; it is opened once a process.
var daemonHandles struct {
	sync.Mutex
	m map[string]windows.Handle
}

// daemonFor returns a handle to the process of the daemon that serves the
// store at root, or false if none does, this process is it or was started
// by it, or RUNWHP_DAEMON=0.
func daemonFor(root string) (windows.Handle, bool) {
	if os.Getenv("RUNWHP_DAEMON") == "0" || os.Getenv(daemonChildEnv) != "" {
		return 0, false
	}
	daemonHandles.Lock()
	defer daemonHandles.Unlock()
	if h, ok := daemonHandles.m[root]; ok {
		return h, h != 0
	}
	if daemonHandles.m == nil {
		daemonHandles.m = map[string]windows.Handle{}
	}
	h := openDaemon(root)
	daemonHandles.m[root] = h
	return h, h != 0
}

// openDaemon opens the process serving the daemon's pipe, which tells its
// pid without a request.
func openDaemon(root string) windows.Handle {
	timeout := 200 * time.Millisecond
	c, err := winio.DialPipe(daemonPipe(root), &timeout)
	if err != nil {
		return 0
	}
	kept := false
	defer func() {
		if !kept {
			c.Close()
		}
	}()
	type fder interface{ Fd() uintptr }
	f, ok := c.(fder)
	if !ok {
		return 0
	}
	var pid uint32
	if windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &pid) != nil || int(pid) == os.Getpid() {
		return 0
	}
	h, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		errorf("warning: runwhp's daemon, process %d, cannot be reached (%v): what runwhp starts in the background ends with this session", pid, err)
		return 0
	}
	// The request goes on this connection: dialling again at once would
	// find the pipe busy, and go-winio then waits 10 ms.
	spareDaemonConn.Lock()
	if spareDaemonConn.m == nil {
		spareDaemonConn.m = map[string]net.Conn{}
	}
	if old := spareDaemonConn.m[root]; old != nil {
		old.Close()
	}
	spareDaemonConn.m[root], kept = c, true
	spareDaemonConn.Unlock()
	return h
}

// spareDaemonConn holds the connection openDaemon made, for the first
// request after it.
var spareDaemonConn struct {
	sync.Mutex
	m map[string]net.Conn
}

// takeDaemonConn returns the spare connection to root's daemon, if there
// is one.
func takeDaemonConn(root string) net.Conn {
	spareDaemonConn.Lock()
	defer spareDaemonConn.Unlock()
	c := spareDaemonConn.m[root]
	delete(spareDaemonConn.m, root)
	return c
}

// forgetDaemon drops the handle to the daemon of root, once it has ended.
func forgetDaemon(root string, h windows.Handle) {
	daemonHandles.Lock()
	defer daemonHandles.Unlock()
	if daemonHandles.m[root] == h {
		delete(daemonHandles.m, root)
		windows.CloseHandle(h)
	}
}

// startBackground starts c in the background: through the store's daemon
// if one runs and direct is false, and otherwise here, detached from this
// process's console and, where its job allows, out of its job.
func startBackground(root string, c bgCommand, direct bool) (*bgProcess, error) {
	if !direct {
		if d, ok := daemonFor(root); ok {
			p, err := spawnThroughDaemon(root, d, c)
			if err == nil {
				return p, nil
			}
			var gone errDaemonGone
			if !errors.As(err, &gone) {
				return nil, err
			}
			forgetDaemon(root, d)
		}
	}
	return startHere(c)
}

// errDaemonGone is a daemon that could not be asked: it has ended, say.
type errDaemonGone struct{ err error }

func (e errDaemonGone) Error() string { return "runwhp's daemon: " + e.err.Error() }

func startHere(c bgCommand) (*bgProcess, error) {
	values := make([]uint64, len(c.inherit))
	handles := make([]syscall.Handle, len(c.inherit))
	for i, h := range c.inherit {
		values[i], handles[i] = uint64(h), syscall.Handle(h)
	}
	// A command is started once, even if starting it failed: each try has
	// one of its own.
	command := func(flags uint32) *exec.Cmd {
		cmd := exec.Command(c.exe, c.args(values)...)
		cmd.Env, cmd.Dir = c.env, c.dir
		if c.stdin != nil {
			cmd.Stdin = c.stdin
		}
		if c.stdout != nil {
			cmd.Stdout = c.stdout
		}
		if c.stderr != nil {
			cmd.Stderr = c.stderr
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, AdditionalInheritedHandles: handles}
		return cmd
	}
	flags := uint32(detachedProcess | windows.CREATE_NEW_PROCESS_GROUP)
	cmd := command(flags | breakawayFromJob)
	err := cmd.Start()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// This process is in a job that does not let its children leave
		// it, as some ssh servers and CI runners make. What it starts then
		// ends when the job does.
		breakawayWarning.Do(func() {
			errorf("warning: this session keeps its processes in a job they cannot leave, so what runwhp starts in the background will stop when the session ends; 'runwhp daemon enable' lets it outlive the session")
		})
		cmd = command(flags)
		err = cmd.Start()
	}
	if err != nil {
		return nil, err
	}
	return &bgProcess{p: cmd.Process}, nil
}

// spawnThroughDaemon has the daemon, whose process d is, start c.
func spawnThroughDaemon(root string, d windows.Handle, c bgCommand) (*bgProcess, error) {
	var theirs []windows.Handle
	// On failure, the daemon's copies are closed again.
	closeTheirs := func() {
		for _, h := range theirs {
			windows.DuplicateHandle(d, h, 0, nil, 0, false, windows.DUPLICATE_CLOSE_SOURCE)
		}
	}
	give := func(h windows.Handle) (uint64, error) {
		var dup windows.Handle
		if err := windows.DuplicateHandle(windows.CurrentProcess(), h, d, &dup, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return 0, err
		}
		theirs = append(theirs, dup)
		return uint64(dup), nil
	}
	giveFile := func(f *os.File) (uint64, error) {
		if f == nil {
			return 0, nil
		}
		return give(windows.Handle(f.Fd()))
	}
	req := spawnRequest{Exe: c.exe, Env: c.env, Dir: c.dir}
	var err error
	if req.Stdin, err = giveFile(c.stdin); err == nil {
		if req.Stdout, err = giveFile(c.stdout); err == nil {
			req.Stderr, err = giveFile(c.stderr)
		}
	}
	for _, h := range c.inherit {
		if err != nil {
			break
		}
		var v uint64
		if v, err = give(h); err == nil {
			req.Inherit = append(req.Inherit, v)
		}
	}
	if err != nil {
		closeTheirs()
		return nil, errDaemonGone{fmt.Errorf("handing it handles: %w", err)}
	}
	req.Args = c.args(req.Inherit)
	body, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://runwhp/spawn", bytes.NewReader(body))
	resp, err := daemonClient(root).Do(hreq)
	if err != nil {
		closeTheirs()
		return nil, errDaemonGone{err}
	}
	defer resp.Body.Close()
	var rep spawnReply
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		// It may have started it: the handles are its to close now.
		return nil, fmt.Errorf("runwhp's daemon: %w", err)
	}
	if rep.Error != "" {
		// It closes the handles it was given, whatever it answers.
		if resp.StatusCode == http.StatusNotFound {
			// A daemon older than this runwhp, which starts nothing.
			return nil, errDaemonGone{errors.New(rep.Error)}
		}
		return nil, fmt.Errorf("runwhp's daemon: %s", rep.Error)
	}
	p, err := os.FindProcess(rep.Pid)
	if err != nil {
		return nil, fmt.Errorf("runwhp's daemon started process %d: %w", rep.Pid, err)
	}
	return &bgProcess{p: p, viaDaemon: true}, nil
}

// spawnable checks that what the daemon is asked to start is a runwhp
// running a container or the Engine API in the background, all it starts.
func spawnable(req spawnRequest) error {
	base := strings.ToLower(filepath.Base(req.Exe))
	if !filepath.IsAbs(req.Exe) || base != "runwhp.exe" && base != "runwhp-compose.exe" {
		return fmt.Errorf("the daemon starts only runwhp.exe, not %s", req.Exe)
	}
	switch {
	case len(req.Args) >= 1 && req.Args[0] == "__supervise":
	case len(req.Args) >= 2 && req.Args[0] == "docker-api" && req.Args[1] == "serve":
	default:
		return fmt.Errorf("the daemon starts only containers' runwhps and the Engine API's, not runwhp %s", strings.Join(req.Args, " "))
	}
	return nil
}

// spawn starts what req asks for, with the handles it was given, which it
// then closes, whatever happens.
func (d *daemon) spawn(w http.ResponseWriter, r *http.Request) {
	var req spawnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, spawnReply{Error: "bad request: " + err.Error()})
		return
	}
	var files []*os.File
	file := func(h uint64, name string) *os.File {
		if h == 0 {
			return nil
		}
		f := os.NewFile(uintptr(h), name)
		files = append(files, f)
		return f
	}
	stdin, stdout, stderr := file(req.Stdin, "stdin"), file(req.Stdout, "stdout"), file(req.Stderr, "stderr")
	handles := make([]syscall.Handle, len(req.Inherit))
	for i, h := range req.Inherit {
		handles[i] = syscall.Handle(h)
	}
	defer func() {
		for _, f := range files {
			f.Close()
		}
		for _, h := range handles {
			windows.CloseHandle(windows.Handle(h))
		}
	}()
	if err := spawnable(req); err != nil {
		d.logf("refused to start %s %s: %v", req.Exe, strings.Join(req.Args, " "), err)
		w.WriteHeader(http.StatusForbidden)
		writeJSON(w, spawnReply{Error: err.Error()})
		return
	}
	cmd := exec.Command(req.Exe, req.Args...)
	cmd.Env, cmd.Dir = append(req.Env, daemonChildEnv+"=1"), req.Dir
	if stdin != nil {
		cmd.Stdin = stdin
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:              detachedProcess | windows.CREATE_NEW_PROCESS_GROUP,
		AdditionalInheritedHandles: handles,
	}
	if err := cmd.Start(); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, spawnReply{Error: err.Error()})
		return
	}
	pid := cmd.Process.Pid
	d.logf("started runwhp %d: %s", pid, strings.Join(req.Args, " "))
	// Its end is waited for here, so that its handle is let go.
	go cmd.Wait()
	writeJSON(w, spawnReply{Pid: pid})
}

// errNoContainerDaemon is what a container that cannot be started through
// the daemon says, for its warning.
var errNoContainerDaemon = errors.New("its bind mounts are on drives the daemon's session cannot see")

// sessionDrives says why a container's runwhp has to start in this
// session rather than the daemon's: a bind mount on a drive this logon
// session has of its own, mapped to a network share or made by subst,
// which the daemon's logon does not have.
func sessionDrives(cfg *container.Config) (string, bool) {
	for _, s := range cfg.Shares {
		vol := filepath.VolumeName(s.Path)
		if len(vol) != 2 || vol[1] != ':' {
			continue // a UNC path is the same everywhere
		}
		root, _ := windows.UTF16PtrFromString(vol + `\`)
		if windows.GetDriveType(root) == windows.DRIVE_REMOTE {
			return vol, true
		}
		target := make([]uint16, 1024)
		name, _ := windows.UTF16PtrFromString(vol)
		if n, err := windows.QueryDosDevice(name, &target[0], uint32(len(target))); err == nil && n > 0 {
			if strings.HasPrefix(windows.UTF16ToString(target), `\??\`) {
				return vol, true // subst
			}
		}
	}
	return "", false
}
