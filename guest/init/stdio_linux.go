//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// stdio connects the container process to the console ports, through pipes
// or, with a terminal, through a pseudo-terminal. The process never gets a
// port itself: a port can be open only once at a time, so the process could
// not reopen /dev/stdout or /dev/stdin.
type stdio struct {
	child           []*os.File // the process's fds 0, 1 and 2
	closeAfterStart []*os.File // init's copies of the process's ends
	// closeAfterEnd is init's copy of a terminal's slave, which it keeps
	// open while the process runs: a pty master reads EIO whenever no
	// slave is open, as when systemd, PID 1, keeps none between the lines
	// it writes to /dev/console, and the output would end there.
	// containerd's console waits through EIO until the process is gone.
	closeAfterEnd []*os.File
	master        *os.File // the pty master, with a terminal
	outputs       []*output
}

// newStdio sets up the process's standard streams and starts relaying them.
// uid owns the terminal, if there is one.
func newStdio(spec *guestspec.Spec, ports map[string]*os.File, uid uint32) (*stdio, error) {
	s := &stdio{}
	stdin := ports[guestspec.PortStdin] // nil unless spec.Stdin
	if spec.TTY {
		master, slave, err := openPTY(filepath.Join(root, "dev/pts"))
		if err != nil {
			return nil, fmt.Errorf("creating the terminal: %w", err)
		}
		// Like login does: the user owns the terminal, group tty.
		if err := slave.Chown(int(uid), 5); err != nil {
			debugf("chown of the terminal: %v", err)
		}
		if spec.Rows > 0 && spec.Cols > 0 {
			if err := setWinsize(master, spec.Rows, spec.Cols); err != nil {
				logf("setting the terminal size: %v", err)
			}
		}
		s.master = master
		s.child = []*os.File{slave, slave, slave}
		s.closeAfterEnd = []*os.File{slave}
		s.output(ports[guestspec.PortStdout], master)
		if stdin != nil {
			go relay(master, stdin)
		}
		return s, nil
	}

	// The pipes are the user's, as runc makes them: a process can open its
	// own by name, /dev/stderr say, as nginx does.
	own := func(f *os.File) {
		if err := f.Chown(int(uid), -1); err != nil {
			debugf("chown of a standard stream: %v", err)
		}
	}
	if stdin != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		own(r)
		s.child = append(s.child, r)
		s.closeAfterStart = append(s.closeAfterStart, r)
		go func() {
			relay(w, stdin)
			w.Close()
		}()
	} else {
		devnull, err := os.Open("/dev/null")
		if err != nil {
			return nil, err
		}
		s.child = append(s.child, devnull)
		s.closeAfterStart = append(s.closeAfterStart, devnull)
	}
	for _, name := range []string{guestspec.PortStdout, guestspec.PortStderr} {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		own(w)
		s.child = append(s.child, w)
		s.closeAfterStart = append(s.closeAfterStart, w)
		s.output(ports[name], r)
	}
	return s, nil
}

func (s *stdio) fds() []uintptr {
	fds := make([]uintptr, len(s.child))
	for i, f := range s.child {
		fds[i] = f.Fd()
	}
	return fds
}

func (s *stdio) output(port, src *os.File) {
	o := &output{dst: port, src: src, ended: make(chan struct{})}
	s.outputs = append(s.outputs, o)
	go o.relay()
}

// started closes init's copies of the process's ends, so that the output
// relays reach end of file once every process holding them is gone: all of
// them if err says the process did not start.
func (s *stdio) started(err error) {
	for _, f := range s.closeAfterStart {
		f.Close()
	}
	if err != nil {
		s.ended()
	}
}

// ended closes the copies init kept while the process ran.
func (s *stdio) ended() {
	for _, f := range s.closeAfterEnd {
		f.Close()
	}
	s.closeAfterEnd = nil
}

// wait waits, once the process has ended, until its output has been passed
// on, however slowly the host takes it. It waits for the output to end as
// well, as it does once no process has it open, but no longer than limit: a
// process left behind may keep it open. It reports whether it ended.
func (s *stdio) wait(limit time.Duration) bool {
	s.ended()
	deadline := time.After(limit)
	ended := true
	for _, o := range s.outputs {
		owed := o.owed()
		select {
		case <-o.ended:
			continue
		case <-deadline:
			// The rest get no more time than it takes to pass on what the
			// process wrote.
			deadline = closedTimer
		}
		if !o.waitPassed(owed) {
			ended = false
		}
	}
	return ended
}

// closedTimer is a deadline that has passed.
var closedTimer = func() <-chan time.Time {
	c := make(chan time.Time)
	close(c)
	return c
}()

// output passes on one of a process's output streams.
type output struct {
	dst, src *os.File
	ended    chan struct{} // closed once src has ended, and all of it is passed on

	mu     sync.Mutex
	taken  int64 // read from src
	passed int64 // and written to dst, or dropped, dst having failed
}

// outputMoved counts the bytes of output passed on, whoever's they are.
var outputMoved atomic.Int64

// owed is how much of the stream has been read once all that waits in src
// now has been: a stream's reads hold the lock, so none is in between.
func (o *output) owed() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	var waiting int32
	if err := ioctl(o.src, syscall.TIOCINQ, unsafe.Pointer(&waiting)); err != nil {
		debugf("what waits in %s: %v", o.src.Name(), err)
	}
	return o.taken + int64(waiting)
}

// waitPassed waits until the stream has been passed on up to owed, or has
// ended, which it reports.
func (o *output) waitPassed(owed int64) bool {
	t := time.NewTicker(5 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-o.ended:
			return true
		default:
		}
		o.mu.Lock()
		passed := o.passed
		o.mu.Unlock()
		if passed >= owed {
			return false
		}
		<-t.C
	}
}

// relay copies src to dst until src ends: end of file for a pipe, EIO for a
// pty master whose last slave is closed. If dst fails, it keeps reading and
// drops the data, so that the process is not left blocked. Reads of up to 64
// KiB, a pipe's capacity, turn many small writes by the process into few
// writes to dst.
func (o *output) relay() {
	defer close(o.ended)
	rc, err := o.src.SyscallConn()
	if err != nil {
		logf("relaying %s: %v", o.src.Name(), err)
		return
	}
	buf := make([]byte, 64<<10)
	failed := false
	for {
		var n int
		var rerr error
		if err := rc.Read(func(fd uintptr) bool {
			o.mu.Lock()
			defer o.mu.Unlock()
			for {
				if n, rerr = syscall.Read(int(fd), buf); rerr != syscall.EINTR {
					break
				}
			}
			if n > 0 {
				o.taken += int64(n)
			}
			return rerr != syscall.EAGAIN
		}); err != nil || rerr != nil || n <= 0 {
			return
		}
		if !failed {
			if _, err := o.dst.Write(buf[:n]); err != nil {
				debugf("relay to %s: %v", o.dst.Name(), err)
				failed = true
			}
		}
		o.mu.Lock()
		o.passed += int64(n)
		o.mu.Unlock()
		outputMoved.Add(int64(n))
	}
}

// relay copies a process's input from src, a port or a connection, to dst
// until src ends. If dst fails, it keeps reading and drops the data, so that
// the writer on the other side of src is not left blocked.
func relay(dst, src *os.File) {
	buf := make([]byte, 64<<10)
	failed := false
	for {
		n, err := src.Read(buf)
		if n > 0 && !failed {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				debugf("relay to %s: %v", dst.Name(), werr)
				failed = true
			}
		}
		if err != nil {
			return
		}
	}
}

// openPTY creates a pseudo-terminal in the devpts instance mounted at pts.
func openPTY(pts string) (master, slave *os.File, err error) {
	master, err = os.OpenFile(filepath.Join(pts, "ptmx"), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	var n uint32
	if err = ioctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err == nil {
		err = ioctl(master, syscall.TIOCGPTN, unsafe.Pointer(&n))
	}
	if err == nil {
		slave, err = os.OpenFile(filepath.Join(pts, strconv.Itoa(int(n))), os.O_RDWR|syscall.O_NOCTTY, 0)
	}
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func setWinsize(f *os.File, rows, cols uint16) error {
	ws := struct{ row, col, xpixel, ypixel uint16 }{rows, cols, 0, 0}
	return ioctl(f, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

// ioctl leaves f in non-blocking mode, which f.Fd() would not.
func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// controller applies the host's Control messages: signals for the container
// process or its process group, held until it has started, and terminal
// sizes. It also sends init's Events to the host.
type controller struct {
	mu         sync.Mutex
	pid        int
	started    bool
	held       []guestspec.Control
	master     *os.File
	rows, cols uint16 // the latest size, for a terminal not made yet

	sendMu sync.Mutex
	port   *os.File // the control port, once open

	// mem is where statistics come from, once init has opened its files.
	mem atomic.Pointer[memFiles]

	// With Spec.WaitStart: whether the host has asked to start the
	// process, the first signal it sent before that, and a wake-up for
	// waitStart.
	waitMode  bool
	startReq  bool
	preSignal int
	wake      chan struct{}

	// clockSet is closed once the clock has been set from the host's time
	// the first time.
	clockSet  chan struct{}
	clockOnce sync.Once

	// shutdown is closed once the host has asked a guest serving files to
	// end.
	shutdown     chan struct{}
	shutdownOnce sync.Once
}

func newController(waitMode bool) *controller {
	return &controller{waitMode: waitMode, wake: make(chan struct{}, 1), clockSet: make(chan struct{}), shutdown: make(chan struct{})}
}

// waitShutdown waits for the host to ask a guest serving files to end, or
// for the control port to close.
func (c *controller) waitShutdown() {
	<-c.shutdown
}

// waitClock waits up to limit for the host's first time to be applied,
// and reports how long it waited and whether it came.
func (c *controller) waitClock(limit time.Duration) (time.Duration, bool) {
	start := time.Now()
	select {
	case <-c.clockSet:
		return 0, true
	default:
	}
	select {
	case <-c.clockSet:
		return time.Since(start), true
	case <-time.After(limit):
		return limit, false
	}
}

// waitStart waits for the host to start the process. It returns 0, or the
// number of a signal the host sent first.
func (c *controller) waitStart() int {
	for {
		c.mu.Lock()
		sig, start := c.preSignal, c.startReq
		c.mu.Unlock()
		if sig != 0 {
			return sig
		}
		if start {
			return 0
		}
		<-c.wake
	}
}

func (c *controller) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// setPort gives send the control port.
func (c *controller) setPort(port *os.File) {
	c.sendMu.Lock()
	c.port = port
	c.sendMu.Unlock()
}

// send writes an Event to the host, if the control port is open.
func (c *controller) send(ev guestspec.Event) {
	line, _ := json.Marshal(ev)
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.port == nil {
		return
	}
	if _, err := c.port.Write(append(line, '\n')); err != nil {
		logf("sending %s: %v", line, err)
	}
}

// listen reads Control messages from the control port until it closes.
func (c *controller) listen(port *os.File) {
	sc := bufio.NewScanner(port)
	for sc.Scan() {
		var m guestspec.Control
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			logf("bad control message %q: %v", sc.Bytes(), err)
			continue
		}
		if m.Signal != 0 {
			c.signal(m)
		}
		if m.Start {
			c.mu.Lock()
			c.startReq = true
			c.mu.Unlock()
			c.notify()
		}
		if m.Rows > 0 && m.Cols > 0 {
			c.resize(m.Rows, m.Cols)
		}
		if m.Time != 0 && !asMember { // a member's clock is the guest's
			setClock(m.Time)
			c.clockOnce.Do(func() { close(c.clockSet) })
		}
		if m.Stats != 0 {
			// Walking /proc takes a while; signals behind it should not wait.
			go c.sendStats(m.Stats)
		}
		if m.Top != 0 {
			go c.sendTop(m.Top)
		}
		if m.Shutdown {
			c.shutdownOnce.Do(func() { close(c.shutdown) })
		}
		if l := m.Limits; l != nil {
			// Not here, as a freeze under way would hold it up.
			go func() {
				reply := *l
				if err := cgroup.setLimits(l.Limits); err != nil {
					reply.Error = err.Error()
				}
				c.send(guestspec.Event{Limits: &reply})
			}()
		}
		if m.MemoryShrink {
			followShrink()
		}
		if n := m.Network; n != nil {
			// A device takes a while to come and go; changeNetwork makes
			// one change at a time.
			go func() {
				reply := changeNetwork(n)
				c.send(guestspec.Event{Network: &reply})
			}()
		}
		if len(m.Unplugged) > 0 {
			// Before any later change or member, which may rescan.
			unplugged(m.Unplugged)
		}
		if sv := m.ServeVolume; sv != nil {
			// Opening the volume takes a moment, which signals should not
			// wait out.
			go func() {
				reply := serveHeld(sv)
				c.send(guestspec.Event{ServeVolume: &reply})
			}()
		}
		if mm := m.Member; mm != nil {
			// Its devices take a while to appear, and it to start.
			go c.member(mm)
		}
		if f := m.Freeze; f != nil {
			// The kernel takes a while to freeze the processes. Signals sent
			// after a thaw, as kill sends them, wait for nothing either way:
			// a frozen process takes them once it thaws.
			go func() {
				reply := &guestspec.Freeze{Seq: f.Seq, Frozen: f.Frozen}
				if err := cgroup.setFrozen(f.Frozen); err != nil {
					reply.Error = err.Error()
				}
				c.send(guestspec.Event{Freeze: reply})
			}()
		}
	}
	debugf("control port closed: %v", sc.Err())
	// No host is left to ask a guest serving files to end.
	c.shutdownOnce.Do(func() { close(c.shutdown) })
}

// sendStats answers a request for statistics, with as much as init can
// read.
func (c *controller) sendStats(seq uint64) {
	st := &guestspec.GuestStats{Seq: seq}
	if mem := c.mem.Load(); mem != nil {
		if data, err := read(mem.meminfo); err == nil {
			f := parseMeminfo(data)
			st.MemTotal, st.MemFree, st.MemAvailable, st.Cached = f["MemTotal"], f["MemFree"], f["MemAvailable"], f["Cached"]
		}
		if mem.ownMemory != nil {
			// A member's own, not the guest's.
			if data, err := read(mem.ownMemory); err == nil {
				if cur, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil {
					st.MemAvailable = st.MemTotal - min(cur, st.MemTotal)
				}
			}
		}
		if mem.ownCPU != nil {
			if data, err := read(mem.ownCPU); err == nil {
				st.CPUTime = cpuUsage(data)
			}
		}
		st.Tasks = mem.tasks()
	}
	c.send(guestspec.Event{Stats: st})
}

func (c *controller) signal(m guestspec.Control) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !c.started && c.waitMode:
		if c.preSignal == 0 {
			c.preSignal = m.Signal
		}
		c.notify()
	case !c.started:
		c.held = append(c.held, m)
	case c.pid > 0:
		// The process leads its own session, so its process group has
		// its pid. -1 is every process but init.
		target, sig := c.pid, syscall.Signal(m.Signal)
		switch {
		case m.All:
			target = -1
		case m.Group:
			target = -c.pid
		}
		if target == -1 && members.n.Load() > 0 {
			// Not the members' processes, nor their inits.
			if mem := c.mem.Load(); mem != nil {
				debugf("sending %v to the container's processes", sig)
				for _, pid := range mem.containerPids() {
					syscall.Kill(pid, sig)
				}
				return
			}
		}
		debugf("sending %v to %d", sig, target)
		if err := syscall.Kill(target, sig); err != nil {
			debugf("signal %v: %v", sig, err)
		}
	}
}

func (c *controller) resize(rows, cols uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rows, c.cols = rows, cols
	if c.master != nil {
		if err := setWinsize(c.master, rows, cols); err != nil {
			logf("resizing the terminal: %v", err)
		}
	}
}

// setTerminal gives resizes a terminal to act on, and applies a size that
// arrived while init was still setting up.
func (c *controller) setTerminal(master *os.File) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.master = master
	if master != nil && c.rows > 0 && c.cols > 0 {
		setWinsize(master, c.rows, c.cols)
	}
}

// start records the process and delivers the signals held for it.
func (c *controller) start(pid int) {
	c.mu.Lock()
	c.pid, c.started = pid, true
	held := c.held
	c.held = nil
	c.mu.Unlock()
	for _, m := range held {
		c.signal(m)
	}
}

// exited stops signals from reaching a pid that may be reused.
func (c *controller) exited() {
	c.mu.Lock()
	c.pid = 0
	c.mu.Unlock()
}

// cpuUsage is cpu.stat's usage_usec.
func cpuUsage(stat []byte) uint64 {
	for line := range strings.SplitSeq(string(stat), "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}
