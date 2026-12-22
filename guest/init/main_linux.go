//go:build linux

// runwhp-init is PID 1 inside a runwhp guest. It mounts the image layers as
// an overlay, runs the container process in it with its standard streams
// relayed to the host through virtio console ports, passes on the host's
// signals and terminal sizes, reports how the process ended, and resets the
// machine so the VMM exits.
//
// The container's process is PID 1 of a PID namespace of its own, below
// init's: see runProcess and protectInit.
//
// The contract with the host is in internal/guestspec.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/guestspec"
)

var (
	console *os.File // the kernel console, for init's own diagnostics
	debug   bool
	// logPrefix starts init's lines on the console; a member init's name
	// the member.
	logPrefix = "runwhp-init: "
)

// logf writes to the kernel console, which the host keeps and shows when
// something goes wrong (or always, with --debug).
func logf(format string, a ...any) {
	if console != nil {
		fmt.Fprintf(console, logPrefix+format+"\n", a...)
	}
}

func debugf(format string, a ...any) {
	if debug {
		logf(format, a...)
	}
}

// failure is an error with the exit code the host should report.
type failure struct {
	code int
	err  error
}

func (f *failure) Error() string { return f.err.Error() }

func fail(code int, format string, a ...any) *failure {
	return &failure{code, fmt.Errorf(format, a...)}
}

func main() {
	// --init's PID 1 is this binary too, bound in the container.
	if filepath.Base(os.Args[0]) == dockerInitName {
		dockerInitMain(os.Args[1:])
	}
	if len(os.Args) > 1 && os.Args[1] == memberArg {
		memberMain()
	}
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "runwhp-init must run as PID 1 inside a runwhp guest")
		os.Exit(1)
	}
	begin, beginNS := time.Now(), monotonic()
	syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	syscall.Mount("sysfs", "/sys", "sysfs", 0, "")
	console, _ = os.OpenFile("/dev/console", os.O_WRONLY, 0)
	protectInit() // before init starts anything
	raiseLimits()

	ctl := newController(false)
	status, err := start(begin, beginNS, ctl)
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
	// The sessions of the volumes this guest serves to other containers go
	// to the volumes' own servers, which take the disks up once this guest
	// lets go of them.
	if h := exportHeld(); h != nil {
		ctl.send(guestspec.Event{Handover: h})
	}
	// What is meant to last reaches the host before the host hears that
	// init is done, as it then stops the machine.
	stopStorage()
	ev := guestspec.Event{Exited: true, Exit: status.Exit, Error: status.Error, Final: true}
	if trace.on {
		stamp("storage stopped")
		ev.Trace = traced()
	}
	ctl.send(ev)
	shutdown()
}

func start(begin time.Time, beginNS int64, ctl *controller) (guestspec.Status, error) {
	var none guestspec.Status
	data, err := os.ReadFile("/" + guestspec.SpecPath)
	if err != nil {
		return none, err
	}
	var spec guestspec.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return none, fmt.Errorf("reading %s: %w", guestspec.SpecPath, err)
	}
	debug = spec.Debug
	if trace.on = spec.Trace; trace.on {
		stampAt("main", beginNS)
		stamp("spec read")
	}
	ctl.waitMode = spec.WaitStart
	debugf("started %d ms after the kernel handed over", time.Since(begin).Milliseconds())
	if spec.Serve == "" {
		usePrivateSys(&spec) // before anything is written to sysfs
	}
	loadModules()

	// Control first: once it is open, the host can send signals.
	want := []portMode{{guestspec.PortControl, os.O_RDWR}, {guestspec.PortStdout, os.O_WRONLY}, {guestspec.PortStderr, os.O_WRONLY}}
	if spec.Stdin {
		want = append(want, portMode{guestspec.PortStdin, os.O_RDONLY})
	}
	if spec.Serve != "" {
		want = want[:1] // no process, so no output
	} else {
		startConfinement(&spec) // while the host connects
	}
	ports, err := openPorts(want, 5*time.Second)
	if p := ports[guestspec.PortControl]; p != nil {
		ctl.setPort(p)
		go ctl.listen(p)
	}
	if err != nil {
		return none, err
	}
	stamp("ports open")
	debugf("console ports open")

	switch spec.Serve {
	case "":
	case guestspec.ServeLayers:
		return none, serveLayers(&spec, ctl)
	case guestspec.ServeRoot:
		return none, serveRoot(&spec, ctl)
	case guestspec.ServeVolume:
		return none, serveVolume(&spec, ctl)
	default:
		return none, fmt.Errorf("init cannot serve %q", spec.Serve)
	}
	return runContainer(&spec, ports, ctl)
}

// runContainer mounts the container's root, prepares it and runs its
// process, with its streams on ports: init's own container's, or a
// member's.
func runContainer(spec *guestspec.Spec, ports map[string]*os.File, ctl *controller) (guestspec.Status, error) {
	var none guestspec.Status
	// While the root is mounted and prepared.
	prepareHostNet(spec)
	if err := mountRoot(spec); err != nil {
		return none, err
	}
	stamp("root mounted")
	debugf("root filesystem mounted from %d layers", spec.Layers)
	if err := prepareRoot(spec); err != nil {
		return none, err
	}
	stamp("root prepared")
	user, err := resolveUser(spec)
	if err != nil {
		return none, err
	}
	if err := mountAll(spec, user); err != nil {
		return none, err
	}
	if err := bindDockerInit(spec); err != nil {
		return none, err
	}
	stamp("mounts made")
	// After the other mounts, so that a volume on /etc gets runwhp's
	// files too, and a mount of the user's own /etc/hosts, say, wins.
	if err := bindEtc(spec); err != nil {
		return none, err
	}
	// Before the container's root covers the initramfs, where init mounts
	// the cgroup hierarchy for itself.
	mem := openMemFiles()
	ctl.mem.Store(mem)
	stamp("cgroups made")
	if spec.MemInfo {
		// While /dev is still the guest's devtmpfs, with /dev/fuse.
		startMemView(mem)
		stamp("meminfo view started")
	}
	bindCgroup(spec)
	if !asMember {
		// And sysfs and runwhp's hosts file, for networks the container
		// joins and leaves as it runs, and the initramfs's root, for its
		// members.
		openHotplug(spec)
	}
	// Before the process starts, and the root hides the hierarchy.
	startHostNet(spec, ctl)
	if err := confinePaths(spec); err != nil {
		return none, err
	}
	if err := enterRoot(); err != nil {
		return none, err
	}
	stamp("root entered")
	// Before the process starts, so that a created container can be copied
	// into.
	startRootServer(spec, user)
	// Before the process starts too, so that only init can claim to replay
	// the host's changes.
	startWatchServer(spec)
	// And the breakers, so that the shared volumes' servers let the
	// container cache what they give it.
	startBreakers(spec)
	stamp("servers started")
	status, err := runProcess(spec, user, ports, ctl, mem)
	if err != nil || !spec.StepEnd {
		return status, err
	}
	// A build step: its changes are read from here, through the root
	// server, before the host asks init to end.
	ctl.send(guestspec.Event{Exited: true, Exit: status.Exit, Error: status.Error})
	stamp("step ended")
	ctl.waitShutdown()
	return status, nil
}

// shutdown resets the machine, if the host has not stopped it already.
func shutdown() {
	err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
	logf("reboot failed: %v", err)
	for {
		time.Sleep(time.Hour)
	}
}

// loadModules loads the kernel modules the host put in the initramfs.
func loadModules() {
	pending, _ := filepath.Glob("/modules/*.ko")
	// A module that needs another fails until that one is loaded, and
	// names do not sort by dependency, so the failures are tried again
	// for as long as something loads.
	for len(pending) > 0 {
		var failed []string
		errs := map[string]error{}
		for _, path := range pending {
			if err := loadModule(path); err != nil {
				failed = append(failed, path)
				errs[path] = err
			} else {
				debugf("loaded module %s", filepath.Base(path))
			}
		}
		if len(failed) == len(pending) {
			for _, path := range failed {
				logf("module %s: %v", filepath.Base(path), errs[path])
			}
			return
		}
		pending = failed
	}
}

func loadModule(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	const sysFinitModule = 313
	var noParams [1]byte
	_, _, errno := syscall.Syscall(sysFinitModule, f.Fd(), uintptr(unsafe.Pointer(&noParams[0])), 0)
	if errno != 0 && errno != syscall.EEXIST {
		return errno
	}
	return nil
}

func readTrimmed(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// poll calls found until it reports true or the limit passes.
func poll(limit time.Duration, found func() bool) bool {
	for deadline := time.Now().Add(limit); ; time.Sleep(2 * time.Millisecond) {
		if found() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

type portMode struct {
	name string
	flag int
}

// openPorts opens the named virtio console ports, in order. The host names
// each port shortly after the driver adds it, so this waits for the names.
func openPorts(want []portMode, limit time.Duration) (map[string]*os.File, error) {
	byName := map[string]string{}
	complete := func() bool {
		dirs, _ := filepath.Glob("/sys/class/virtio-ports/vport*")
		for _, dir := range dirs {
			if name := readTrimmed(dir + "/name"); name != "" {
				byName[name] = filepath.Base(dir)
			}
		}
		for _, p := range want {
			if byName[p.name] == "" {
				return false
			}
		}
		return true
	}
	ok := poll(limit, complete)
	ports := map[string]*os.File{}
	for _, p := range want {
		dev := byName[p.name]
		if dev == "" {
			continue
		}
		f, err := os.OpenFile("/dev/"+dev, p.flag, 0)
		if err != nil {
			return ports, fmt.Errorf("opening console port %s: %w", p.name, err)
		}
		ports[p.name] = f
	}
	if !ok {
		return ports, fmt.Errorf("console ports did not appear (found %v)", byName)
	}
	return ports, nil
}
