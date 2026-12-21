//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// A member init runs a member: a container in the guest of another, which
// shares its network. Init starts it, as /init with memberArg, as pid 1 of
// a PID namespace of its own, with mount, UTS and IPC namespaces of its
// own, in the initramfs's root, below the guest's own container's. It then
// does as init does for a container, but for what is the guest's: the
// network, the clock, the guest's memory and the files of etcDir, which it
// binds as the host container's are. Its link with init is fd 3.

// memberArg is init's first argument when it is a member init.
const memberArg = "member"

// memberLinkFD is the member init's end of its link with init: init writes
// the member's spec on it, as one JSON line, and later memberEnd; the
// member init writes memberListening once it listens for its streams.
const memberLinkFD = 3

const (
	memberListening = "listening"
	memberEnd       = "end"
)

// memberIndex is the member's index in a member init, 0 in init: its
// disks, file systems and ports are those guestspec names for it.
var memberIndex int

func serial(s string) string { return guestspec.MemberSerial(memberIndex, s) }
func fsTag(t string) string  { return guestspec.MemberFSTag(memberIndex, t) }
func port(p uint32) uint32   { return guestspec.MemberPort(memberIndex, p) }

// memberStreamWait is how long a member init waits for its runwhp to open
// its streams, once it listens for them.
const memberStreamWait = 10 * time.Second

// memberDirs are where init mounts what it mounts in the initramfs: a
// member init mounts a tmpfs of its own over each, which hides the host
// container's mounts there from its own.
var memberDirs = []string{"/layers", "/rw", "/shares", delegatedDir, "/volumes", "/anon", socketDir}

// memberMain runs a member init, and does not return.
func memberMain() {
	begin, beginNS := time.Now(), monotonic()
	console, _ = os.OpenFile("/dev/console", os.O_WRONLY, 0)
	protectInit()
	asMember = true
	ctl := newController(false)
	status, err := startMember(begin, beginNS, ctl)
	if err != nil {
		var f *failure
		if e, ok := err.(*failure); ok {
			f = e
		} else {
			f = &failure{guestspec.ExitRuntime, err}
		}
		logf("%v", f.err)
		status = guestspec.Status{Exit: f.code, Error: f.err.Error()}
	}
	stamp("exiting")
	stopStorage()
	ev := guestspec.Event{Exited: true, Exit: status.Exit, Error: status.Error, Final: true}
	if trace.on {
		stamp("storage stopped")
		ev.Trace = traced()
	}
	ctl.send(ev)
	os.Exit(0)
}

func startMember(begin time.Time, beginNS int64, ctl *controller) (guestspec.Status, error) {
	var none guestspec.Status
	link := os.NewFile(memberLinkFD, "link")
	r := bufio.NewReader(link)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return none, fmt.Errorf("reading the member's spec: %w", err)
	}
	var spec guestspec.Spec
	if err := json.Unmarshal(line, &spec); err != nil {
		return none, fmt.Errorf("reading the member's spec: %w", err)
	}
	memberIndex = spec.Member
	logPrefix = fmt.Sprintf("runwhp-init m%d: ", memberIndex)
	containerCgroupDir = memberCgroupDir(memberIndex)
	debug = spec.Debug
	if trace.on = spec.Trace; trace.on {
		stampAt("main", beginNS)
		stamp("spec read")
	}
	ctl.waitMode = spec.WaitStart
	debugf("member init started %d ms after init forked it", time.Since(begin).Milliseconds())
	if err := isolateMember(); err != nil {
		return none, err
	}
	startConfinement(&spec)
	ln, err := listenVsock(port(guestspec.StreamPort))
	if err != nil {
		return none, fmt.Errorf("listening for the member's streams: %w", err)
	}
	if _, err := link.WriteString(memberListening + "\n"); err != nil {
		unix.Close(ln)
		return none, fmt.Errorf("telling init the member listens: %w", err)
	}
	// Init asks the member to end on the link, as the guest's container
	// ends, or as its runwhp goes. Before the process has started, the
	// streams' wait ends; after, every process is killed.
	ended := make(chan struct{})
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil || strings.TrimSpace(line) == memberEnd {
				break
			}
		}
		close(ended)
		ctl.signal(guestspec.Control{Signal: int(syscall.SIGKILL), All: true})
	}()
	want := []string{guestspec.PortControl, guestspec.PortStdout, guestspec.PortStderr}
	if spec.Stdin {
		want = append(want, guestspec.PortStdin)
	}
	ports, err := acceptStreams(ln, want, memberStreamWait, ended)
	unix.Close(ln)
	if p := ports[guestspec.PortControl]; p != nil {
		ctl.setPort(p)
		go ctl.listen(p)
	}
	if err != nil {
		return none, err
	}
	stamp("ports open")
	return runContainer(&spec, ports, ctl)
}

// isolateMember keeps the member init's mounts from the host container's,
// and theirs from it: its /proc is its PID namespace's, and what init
// mounted in the initramfs is hidden below tmpfs mounts of its own.
func isolateMember() error {
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("making the member's mounts private: %w", err)
	}
	if err := syscall.Mount("proc", "/proc", "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mounting the member's /proc: %w", err)
	}
	for _, dir := range memberDirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "mode=755"); err != nil {
			return fmt.Errorf("mounting tmpfs on %s: %w", dir, err)
		}
	}
	return nil
}

// listenVsock listens on a vsock port of the guest's.
func listenVsock(p uint32) (int, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: p}); err != nil {
		unix.Close(fd)
		return -1, err
	}
	// Room for the containers connecting at once to a volume served.
	if err := unix.Listen(fd, 64); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// acceptStreams takes the connections a member's runwhp opens for its
// streams, each named by a StreamHello, until it has those want names, the
// limit passes, or ended is closed.
func acceptStreams(ln int, want []string, limit time.Duration, ended <-chan struct{}) (map[string]*os.File, error) {
	ports := map[string]*os.File{}
	deadline := time.Now().Add(limit)
	have := func() bool {
		for _, name := range want {
			if ports[name] == nil {
				return false
			}
		}
		return true
	}
	fds := []unix.PollFd{{Fd: int32(ln), Events: unix.POLLIN}}
	for !have() {
		select {
		case <-ended:
			return ports, errors.New("the member was ended before its runwhp opened its streams")
		default:
		}
		left := time.Until(deadline)
		if left <= 0 {
			return ports, fmt.Errorf("the member's runwhp did not open its streams within %v", limit)
		}
		fds[0].Revents = 0
		if _, err := unix.Poll(fds, int(min(left, 100*time.Millisecond)/time.Millisecond)+1); err != nil && !errors.Is(err, unix.EINTR) {
			return ports, err
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}
		nfd, _, err := unix.Accept4(ln, unix.SOCK_CLOEXEC)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil {
			return ports, err
		}
		f := os.NewFile(uintptr(nfd), "stream")
		hello, err := readLine(f)
		var h guestspec.StreamHello
		if err == nil {
			err = json.Unmarshal(hello, &h)
		}
		if err != nil || !wanted(want, h.Stream) || ports[h.Stream] != nil {
			logf("a stream connection that is not one wanted (%q): %v", hello, err)
			f.Close()
			continue
		}
		ports[h.Stream] = f
	}
	return ports, nil
}

func wanted(want []string, name string) bool {
	for _, w := range want {
		if w == name {
			return true
		}
	}
	return false
}
