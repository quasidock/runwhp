//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// terminals are the container's: those of its own devpts, group tty's.
func terminals() guestproc.Terminal {
	return guestproc.Terminal{Open: func() (master, slave *os.File, err error) { return openPTY(filepath.Join(root, "dev/pts")) }, Group: 5}
}

// openPTY creates a pseudo-terminal in the devpts instance mounted at pts.
func openPTY(pts string) (master, slave *os.File, err error) {
	master, err = os.OpenFile(filepath.Join(pts, "ptmx"), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	var n uint32
	if err = guestproc.Ioctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err == nil {
		err = guestproc.Ioctl(master, syscall.TIOCGPTN, unsafe.Pointer(&n))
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
		if err := guestproc.SetWinsize(c.master, rows, cols); err != nil {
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
		guestproc.SetWinsize(master, c.rows, c.cols)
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
