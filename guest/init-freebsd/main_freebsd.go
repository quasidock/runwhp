// runwhp-init-freebsd is PID 1 inside a runwhp guest that runs a FreeBSD
// container. It mounts the container's root, makes a jail with a network
// stack of its own, runs the container's process in it with its standard
// streams relayed to the host over the control link, passes on the host's
// signals and terminal sizes, and reports how the process ended, after
// which the host stops the machine.
//
// The contract with the host is in internal/guestspec: see freebsd.go and
// link.go there for what differs from a Linux guest's.
package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

var (
	console *os.File // the kernel console, for init's own diagnostics
	debug   bool
	begin   = time.Now()
)

func logf(format string, a ...any) {
	if console != nil {
		fmt.Fprintf(console, "runwhp-init: "+format+"\n", a...)
	}
}

func debugf(format string, a ...any) {
	if debug {
		logf("%4d ms  "+format, append([]any{time.Since(begin).Milliseconds()}, a...)...)
	}
}

func fail(code int, format string, a ...any) *guestproc.Failure {
	return guestproc.Fail(code, format, a...)
}

// children are init's; the reaper starts with init itself, not with the
// helper.
var children *guestproc.Reaper

func main() {
	if len(os.Args) > 2 {
		switch os.Args[1] {
		case netHelperArg:
			netHelper()
			return
		case netChangeHelperArg:
			netChangeHelper()
			return
		case replayHelperArg:
			replayHelper()
			return
		case limitHelperArg:
			limitHelper()
			return
		case rootHelperArg:
			if err := rootHelper(); err != nil {
				line, _ := json.Marshal(guestspec.RootReply{Error: err.Error()})
				os.Stdin.Write(append(line, '\n')) // the connection
				os.Exit(1)
			}
			return
		}
	}
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "runwhp-init-freebsd must run as PID 1 inside a runwhp guest")
		os.Exit(1)
	}
	guestproc.Logf, guestproc.Debugf = logf, debugf
	// PID 1 starts with no standard streams.
	for fd := range 3 {
		if n, err := unix.Open("/dev/null", unix.O_RDWR, 0); err == nil && n != fd {
			unix.Close(n)
		}
	}
	// The kernel booted mute, unless with --debug.
	sysctlSet("kern.consmute", int32Bytes(0))
	console, _ = os.OpenFile("/dev/console", os.O_WRONLY|unix.O_NOCTTY, 0)
	children = guestproc.NewReaper()

	ctl := newController()
	status, err := start(ctl)
	if err != nil {
		f := guestproc.AsFailure(err)
		logf("%v", f)
		status = guestspec.Status{Exit: f.Code, Error: f.Error()}
	}
	// What is meant to last reaches the host before the host hears that
	// init is done, as it then stops the machine.
	unmountAll()
	ctl.send(guestspec.Event{Exited: true, Exit: status.Exit, Error: status.Error, Final: true})
	debugf("done")
	if ctl.conn == nil {
		// Nobody heard: end the machine, which says so.
		unix.Syscall(unix.SYS_REBOOT, 0x4, 0, 0) // RB_NOSYNC: all is unmounted
	}
	time.Sleep(10 * time.Second) // the host stops the machine
	logf("the host did not stop the machine")
	unix.Syscall(unix.SYS_REBOOT, 0x4, 0, 0)
	for {
		time.Sleep(time.Hour)
	}
}

func start(ctl *controller) (guestspec.Status, error) {
	var none guestspec.Status
	data, err := os.ReadFile("/" + guestspec.SpecFile)
	if err != nil {
		return none, err
	}
	var spec guestspec.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return none, fmt.Errorf("reading %s: %w", guestspec.SpecFile, err)
	}
	debug = spec.Debug
	debugf("init is running")
	if b := spec.FreeBSD; b != nil && b.Now != 0 {
		setClock(b.Now)
	}

	// The link first, and its control stream: with it, the host can send
	// signals, and hears what fails.
	link, err := interfaceWith(guestspec.LinkMAC)
	if err != nil {
		return none, fmt.Errorf("the control link: %w", err)
	}
	if err := widenTCP(); err != nil {
		return none, err
	}
	if err := configure(link, netip.MustParsePrefix(guestspec.LinkGuest), guestspec.LinkMTU); err != nil {
		return none, fmt.Errorf("the control link: %w", err)
	}
	control, err := openStream(guestspec.PortControl)
	if err != nil {
		return none, err
	}
	ctl.waitMode = spec.WaitStart
	ctl.setConn(control)
	go ctl.listen(control)
	debugf("the control link is up on %s", link)

	devs, err := disks()
	if err != nil {
		return none, err
	}
	if err := prepareDisks(&spec, devs); err != nil {
		return none, err
	}
	switch spec.Serve {
	case "":
		return runContainer(&spec, devs, ctl)
	case guestspec.ServeBase:
		return none, makeBase(&spec, devs)
	case guestspec.ServeRoot:
		return none, serveRoot(&spec, devs, ctl)
	}
	return none, fmt.Errorf("init cannot serve %q", spec.Serve)
}
