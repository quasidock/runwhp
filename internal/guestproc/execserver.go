//go:build linux || freebsd

package guestproc

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// ExecServer serves runwhp exec on guestspec.ExecPort: it runs further
// processes in the container, each with streams of its own over connections
// from the host.
type ExecServer struct {
	Spec     *guestspec.Spec // the container's
	Root     string          // of the container
	Children *Reaper
	Terminal Terminal
	// Start starts exe in the container for an exec, as syscall.ForkExec
	// does.
	Start func(ex *guestspec.Exec, exe string, attr *syscall.ProcAttr) (int, error)
	// Close closes a connection to the host, once the host is sure to get
	// what was written to it; nil is the file's own Close, for one that
	// loses nothing.
	Close func(conn *os.File)

	mu       sync.Mutex
	sessions map[string]*execSession
	next     int
	active   sync.WaitGroup // sessions not yet done reporting
}

// execSession is one runwhp exec.
type execSession struct {
	id      string
	exec    *guestspec.Exec
	ctl     *os.File
	want    []string
	streams map[string]*os.File
	ready   chan struct{} // closed once every stream is attached

	sendMu sync.Mutex
}

func (s *ExecServer) close(conn *os.File) {
	if s.Close != nil {
		s.Close(conn)
		return
	}
	conn.Close()
}

// Serve takes connections from the host, each of which accept returns, until
// accept fails.
func (s *ExecServer) Serve(accept func() (*os.File, error)) {
	s.sessions = map[string]*execSession{}
	go func() {
		for {
			conn, err := accept()
			if err != nil {
				Logf("runwhp exec: accept: %v", err)
				return
			}
			go s.handle(conn)
		}
	}()
}

// Wait waits for every session to report how its process ended, until none
// has passed any output on for limit. Init calls it once the container's
// process has ended and everything has been killed.
func (s *ExecServer) Wait(limit time.Duration) {
	if s == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		s.active.Wait()
		close(done)
	}()
	for moved := outputMoved.Load(); ; {
		select {
		case <-done:
			return
		case <-time.After(limit):
		}
		now := outputMoved.Load()
		if now == moved {
			Logf("runwhp exec sessions still reporting, and passing nothing on, %v after the container ended", limit)
			return
		}
		moved = now
	}
}

// ReadLine reads one line from f a byte at a time, so that nothing after
// it is consumed: on a stream's connection, the stream follows.
func ReadLine(f *os.File) ([]byte, error) {
	var line []byte
	b := make([]byte, 1)
	for len(line) < 64<<10 {
		if _, err := f.Read(b); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		line = append(line, b[0])
	}
	return nil, errors.New("line too long")
}

func (s *ExecServer) handle(conn *os.File) {
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := ReadLine(conn)
	conn.SetReadDeadline(time.Time{})
	var h guestspec.ExecHello
	if err == nil {
		err = json.Unmarshal(line, &h)
	}
	switch {
	case err != nil:
		Debugf("runwhp exec: bad hello: %v", err)
		conn.Close()
	case h.Exec != nil:
		s.run(conn, h.Exec)
	case h.Attach != "":
		s.attach(conn, h.Attach, h.Stream)
	default:
		conn.Close()
	}
}

func (e *execSession) send(ev guestspec.ExecEvent) {
	line, _ := json.Marshal(ev)
	e.sendMu.Lock()
	defer e.sendMu.Unlock()
	if _, err := e.ctl.Write(append(line, '\n')); err != nil {
		Debugf("runwhp exec %s: %v", e.id, err)
	}
}

func (s *ExecServer) attach(conn *os.File, id, stream string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.sessions[id]
	wanted := false
	if e != nil {
		for _, w := range e.want {
			wanted = wanted || w == stream
		}
	}
	if !wanted || e.streams[stream] != nil {
		Debugf("runwhp exec: unexpected stream %q for session %q", stream, id)
		conn.Close()
		return
	}
	e.streams[stream] = conn
	if len(e.streams) == len(e.want) {
		close(e.ready)
	}
}

// run runs one session: prepares the process, waits for its streams,
// starts it, passes on signals and terminal sizes, and reports how it
// ended.
func (s *ExecServer) run(ctl *os.File, ex *guestspec.Exec) {
	s.active.Add(1)
	defer s.active.Done()
	defer s.close(ctl)
	s.mu.Lock()
	s.next++
	e := &execSession{id: strconv.Itoa(s.next), exec: ex, ctl: ctl, streams: map[string]*os.File{}, ready: make(chan struct{})}
	switch {
	case ex.Detach:
	case ex.TTY:
		e.want = []string{guestspec.PortStdout}
	default:
		e.want = []string{guestspec.PortStdout, guestspec.PortStderr}
	}
	if ex.Stdin && !ex.Detach {
		e.want = append(e.want, guestspec.PortStdin)
	}
	s.sessions[e.id] = e
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.sessions, e.id)
		s.mu.Unlock()
		for _, f := range e.streams {
			f.Close()
		}
	}()
	failed := func(err error) {
		e.send(guestspec.ExecEvent{Exited: true, Exit: AsFailure(err).Code, Error: err.Error()})
	}

	p, err := s.prepare(ex)
	if err != nil {
		failed(err)
		return
	}
	e.send(guestspec.ExecEvent{ID: e.id, Streams: e.want})
	if len(e.want) > 0 {
		select {
		case <-e.ready:
		case <-time.After(5 * time.Second):
			failed(errors.New("the streams of runwhp exec never all arrived"))
			return
		}
	}

	var streams *Stdio
	if ex.Detach {
		streams, err = NullStdio()
	} else {
		streams, err = NewStdio(&guestspec.Spec{TTY: ex.TTY, Rows: ex.Rows, Cols: ex.Cols}, e.streams, p.user.UID, s.Terminal)
	}
	if err != nil {
		failed(err)
		return
	}
	attr := &syscall.ProcAttr{
		Dir:   p.cwd,
		Env:   p.env,
		Files: streams.FDs(),
		Sys: &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: p.user.UID, Gid: p.user.GID, Groups: p.user.Groups},
			Setsid:     true,
			Setctty:    ex.TTY,
			Ctty:       0,
		},
	}
	Debugf("runwhp exec %s: %q as %d:%d in %s", e.id, ex.Args, p.user.UID, p.user.GID, p.cwd)
	pid, done, err := s.Children.Start(func() (int, error) { return s.Start(ex, p.exe, attr) })
	streams.Started(err)
	if err != nil {
		failed(ExecFailure(ex.Args[0], err))
		return
	}
	e.send(guestspec.ExecEvent{Started: true, Pid: pid})
	if ex.Detach {
		// Whoever started it may still be listening, as the Engine API
		// does to report how it ended; runwhp exec -d has gone already,
		// and the process goes on without it.
		e.send(guestspec.ExecEvent{Exited: true, Exit: ExitCode(<-done)})
		return
	}
	go e.control(pid, streams.Master)
	code := ExitCode(<-done)
	if !streams.Wait(2 * time.Second) {
		Debugf("runwhp exec %s: its output is still open 2 s after the process ended", e.id)
	}
	for _, f := range e.streams {
		s.close(f)
	}
	e.send(guestspec.ExecEvent{Exited: true, Exit: code})
}

// control applies the host's Control messages to the session's process
// until the control connection closes.
func (e *execSession) control(pid int, master *os.File) {
	sc := bufio.NewScanner(e.ctl)
	for sc.Scan() {
		var m guestspec.Control
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Signal != 0 {
			target := pid
			if m.Group {
				target = -pid
			}
			syscall.Kill(target, Signal(m.Signal))
		}
		if m.Rows > 0 && m.Cols > 0 && master != nil {
			SetWinsize(master, m.Rows, m.Cols)
		}
	}
}

// execProcess is what a runwhp exec runs, resolved in the container.
type execProcess struct {
	exe, cwd string
	env      []string
	user     passwd.User
}

// prepare resolves an exec's user, environment, working directory and
// command in the container, as it is now.
func (s *ExecServer) prepare(ex *guestspec.Exec) (*execProcess, error) {
	if len(ex.Args) == 0 {
		return nil, Fail(guestspec.ExitRuntime, "no command given")
	}
	who := s.Spec.User
	if ex.User != "" {
		who = ex.User
	}
	user, err := ResolveUser(s.Root, &guestspec.Spec{User: who, GroupAdd: s.Spec.GroupAdd})
	if err != nil {
		return nil, Fail(guestspec.ExitCannotInvoke, "%v", err)
	}
	env := Env(s.Spec.Env, s.Spec.Hostname, user, ex.TTY)
	env = append(env, ex.Env...)
	cwd := ex.Cwd
	if cwd == "" {
		cwd = s.Spec.Cwd
	}
	if cwd == "" {
		cwd = "/"
	}
	if !path.IsAbs(cwd) {
		return nil, Fail(guestspec.ExitCannotInvoke, "working directory %q is not absolute", cwd)
	}
	dir, err := Resolve(s.Root, cwd)
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Stat(dir); err == nil && !fi.IsDir() {
			err = syscall.ENOTDIR
		}
	}
	if err != nil {
		return nil, Fail(guestspec.ExitCannotInvoke, "working directory %s does not exist", cwd)
	}
	exe, err := LookPath(s.Root, ex.Args[0], cwd, LookupEnv(env, "PATH"))
	if err != nil {
		return nil, err
	}
	return &execProcess{exe: exe, cwd: cwd, env: env, user: user}, nil
}
