package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// controller applies the host's Control messages, and sends it init's
// Events.
type controller struct {
	mu         sync.Mutex
	pid        int
	started    bool
	held       []guestspec.Control // signals for a process not started yet
	master     *os.File
	rows, cols uint16
	jail       int // the container's

	// With Spec.WaitStart: whether the host has asked to start the
	// process, the first signal it sent before that, and a wake-up for
	// waitStart.
	waitMode  bool
	startReq  bool
	preSignal int
	wake      chan struct{}

	clockSet  chan struct{} // closed once the clock has been set
	clockOnce sync.Once

	shutdown     chan struct{} // closed once the host has had what init serves
	shutdownOnce sync.Once

	sendMu sync.Mutex
	conn   *os.File
}

func newController() *controller {
	return &controller{wake: make(chan struct{}, 1), clockSet: make(chan struct{}), shutdown: make(chan struct{})}
}

func (c *controller) setConn(f *os.File) {
	c.sendMu.Lock()
	c.conn = f
	c.sendMu.Unlock()
}

func (c *controller) send(ev guestspec.Event) {
	line, _ := json.Marshal(ev)
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.conn == nil {
		return
	}
	if _, err := c.conn.Write(append(line, '\n')); err != nil {
		logf("sending %s: %v", line, err)
	}
}

func (c *controller) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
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

func (c *controller) listen(conn *os.File) {
	sc := bufio.NewScanner(conn)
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
		if m.Time != 0 {
			setClock(m.Time)
			c.clockOnce.Do(func() { close(c.clockSet) })
		}
		if m.Stats != 0 {
			go c.sendStats(m.Stats)
		}
		if m.Shutdown {
			c.shutdownOnce.Do(func() { close(c.shutdown) })
		}
	}
	debugf("the control stream closed: %v", sc.Err())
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
		target, sig := c.pid, guestproc.Signal(m.Signal)
		switch {
		case m.All:
			target = -1 // every process but init and the kernel's
		case m.Group:
			target = -c.pid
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

// setTerminal gives resizes a terminal, and applies one that came before.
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

// setClock brings the guest's clock to host, the host's time in nanoseconds
// since the epoch.
func setClock(host int64) {
	offset := time.Duration(host - time.Now().UnixNano())
	step, ok := guestproc.ClockAction(offset)
	if !ok {
		return
	}
	var err error
	if step {
		ts := unix.NsecToTimespec(time.Now().Add(offset).UnixNano())
		if _, _, e := unix.Syscall(unix.SYS_CLOCK_SETTIME, unix.CLOCK_REALTIME, uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
			err = e
		}
	} else {
		tv := unix.NsecToTimeval(offset.Nanoseconds())
		err = unix.Adjtime(&tv, nil)
	}
	if err != nil {
		logf("setting the clock by %v: %v", offset, err)
		return
	}
	debugf("the clock was %v behind the host's; stepped: %v", offset, step)
}

// sendStats answers a request for statistics.
func (c *controller) sendStats(seq uint64) {
	st := &guestspec.GuestStats{Seq: seq}
	page := uint64(os.Getpagesize())
	pages := func(name string) uint64 {
		v, _ := unix.SysctlUint32("vm.stats.vm." + name)
		return uint64(v) * page
	}
	st.MemTotal, st.MemFree = pages("v_page_count"), pages("v_free_count")
	st.Cached = pages("v_inactive_count") + pages("v_laundry_count")
	st.MemAvailable = min(st.MemFree+st.Cached, st.MemTotal)
	c.mu.Lock()
	jid := c.jail
	c.mu.Unlock()
	st.Tasks = threadsIn(jid)
	c.send(guestspec.Event{Stats: st})
}

// kinfo is a struct kinfo_proc, of kern.proc.proc: a process.
type kinfo []byte

// Where it has what init reads of it: see sys/user.h. Its size comes first.
const (
	kinfoPID     = 0x48
	kinfoJail    = 0x250
	kinfoThreads = 0x254
)

func (k kinfo) int32(at int) int { return int(int32(binary.LittleEndian.Uint32(k[at:]))) }
func (k kinfo) pid() int         { return k.int32(kinfoPID) }

// jailed lists the processes in jail jid.
func jailed(jid int) []kinfo {
	b, err := unix.SysctlRaw("kern.proc.proc")
	if err != nil {
		return nil
	}
	var out []kinfo
	for len(b) >= 4 {
		size := int(binary.LittleEndian.Uint32(b))
		if size < kinfoThreads+4 || size > len(b) {
			break
		}
		if k := kinfo(b[:size]); k.int32(kinfoJail) == jid {
			out = append(out, k)
		}
		b = b[size:]
	}
	return out
}

// threadsIn counts the threads of the processes in jail jid.
func threadsIn(jid int) int {
	n := 0
	for _, k := range jailed(jid) {
		n += k.int32(kinfoThreads)
	}
	return n
}
