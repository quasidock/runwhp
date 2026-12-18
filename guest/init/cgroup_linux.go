//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// containerCgroup is the cgroup the container's processes run in, those
// of runwhp exec included, below the root one init stays in: freezing it
// pauses the container while init goes on serving the host.
type containerCgroup struct {
	dir    *os.File // the cgroup's directory, for CLONE_INTO_CGROUP
	freeze *os.File // cgroup.freeze
	events *os.File // cgroup.events
	// controls are the cgroup.subtree_control files of the cgroups above
	// it, the root's first, which give it its controllers.
	controls []*os.File
	mu       sync.Mutex
}

// cgroup is the container's cgroup, or nil if init could not make it; the
// container then runs in the root cgroup, and cannot be paused.
var cgroup *containerCgroup

// pod is the cgroup of the guest's containers, its own and its members',
// in which init holds their memory.high in a guest that grows; nil if init
// could not make it.
var pod *containerCgroup

// podCgroupDir is the pod's cgroup, below cgroupDir.
const podCgroupDir = cgroupDir + "/pod"

// containerCgroupDir is the container's cgroup, in the pod: a member's is
// pod/m<index>.
var containerCgroupDir = podCgroupDir + "/container"

// memberCgroupDir is member k's cgroup.
func memberCgroupDir(k int) string { return podCgroupDir + "/m" + strconv.Itoa(k) }

// makeContainerCgroup makes the pod's cgroup, if missing, and the
// container's in it, once the hierarchy is mounted at cgroupDir, and opens
// what init needs of them before the container's root hides them.
func makeContainerCgroup() {
	if err := os.Mkdir(podCgroupDir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		logf("making the pod's cgroup: %v", err)
		return
	}
	p := &containerCgroup{}
	var err error
	if p.dir, err = os.OpenFile(podCgroupDir, os.O_RDONLY|syscall.O_DIRECTORY, 0); err != nil {
		logf("opening the pod's cgroup: %v", err)
		return
	}
	rootControl, err := os.OpenFile(cgroupDir+"/cgroup.subtree_control", os.O_WRONLY, 0)
	if err != nil {
		logf("opening cgroup.subtree_control: %v", err)
	}
	podControl, err := os.OpenFile(podCgroupDir+"/cgroup.subtree_control", os.O_WRONLY, 0)
	if err != nil {
		logf("opening the pod's cgroup.subtree_control: %v", err)
	}
	g, err := openCgroup(containerCgroupDir)
	if err != nil {
		logf("making the container's cgroup: %v", err)
		return
	}
	if rootControl != nil {
		p.controls = []*os.File{rootControl}
		if podControl != nil {
			g.controls = []*os.File{rootControl, podControl}
		}
	}
	pod, cgroup = p, g
}

// removeChild removes the cgroup name below g, and those below it,
// which have no processes. One already gone is removed.
func (g *containerCgroup) removeChild(name string) error {
	if g == nil || g.dir == nil {
		return nil
	}
	return removeCgroupAt(int(g.dir.Fd()), name)
}

func removeCgroupAt(dirfd int, name string) error {
	fd, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err == syscall.ENOENT {
		return nil
	}
	if err != nil {
		return err
	}
	d := os.NewFile(uintptr(fd), name)
	entries, err := d.ReadDir(-1)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				if err = removeCgroupAt(fd, e.Name()); err != nil {
					break
				}
			}
		}
	}
	d.Close()
	if err != nil {
		return err
	}
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT {
		return err
	}
	return nil
}

// openCgroup makes the cgroup dir, if missing, and opens it.
func openCgroup(dir string) (*containerCgroup, error) {
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	g := &containerCgroup{}
	var err error
	if g.dir, err = os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0); err == nil {
		if g.freeze, err = os.OpenFile(dir+"/cgroup.freeze", os.O_WRONLY, 0); err == nil {
			g.events, err = os.Open(dir + "/cgroup.events")
		}
	}
	if err != nil {
		for _, f := range []*os.File{g.dir, g.freeze, g.events} {
			if f != nil {
				f.Close()
			}
		}
		return nil, err
	}
	return g, nil
}

// procAttr puts a process to be started in the container's cgroup.
func (g *containerCgroup) procAttr(sys *syscall.SysProcAttr) {
	if g != nil {
		sys.UseCgroupFD, sys.CgroupFD = true, int(g.dir.Fd())
	}
}

// delegatedControllers are those a privileged container gets, for the
// cgroups it makes below its own, as docker:dind and BuildKit make them.
var delegatedControllers = []string{"cpu", "cpuset", "io", "memory", "pids"}

// initCgroupNS is init's own cgroup namespace, which a thread that has
// entered the container's to start an exec goes back to.
var initCgroupNS *os.File

// mainPid is the container process's pid, once it has started: execs enter
// its cgroup namespace.
var mainPid atomic.Int32

// bindCgroup shows the container its cgroup at /sys/fs/cgroup, as the root
// of a cgroup namespace of its own, as Docker does: read-only, unless the
// container is privileged, which also gets the controllers enabled for it
// to delegate. It is called before enterRoot, while the hierarchy init
// mounted for itself is still in reach. It binds the cgroup too where a
// MountCgroup mount says, as a bind of the host's /sys/fs/cgroup would
// show the host's, read-only if the mount is.
func bindCgroup(spec *guestspec.Spec) {
	if cgroup == nil {
		for _, m := range spec.Mounts {
			if m.Kind == guestspec.MountCgroup {
				logf("no cgroup to bind at %s", m.Target)
			}
		}
		return
	}
	ns, err := os.Open("/proc/self/ns/cgroup")
	if err != nil {
		logf("opening init's cgroup namespace: %v", err)
		return
	}
	initCgroupNS = ns
	if spec.Privileged {
		enableControllers(cgroupDir + "/cgroup.subtree_control")
		enableControllers(podCgroupDir + "/cgroup.subtree_control")
	}
	target := filepath.Join(root, "sys/fs/cgroup")
	if err := syscall.Mount(containerCgroupDir, target, "", syscall.MS_BIND, ""); err != nil {
		logf("binding the container's cgroup at /sys/fs/cgroup: %v", err)
		return
	}
	flags := uintptr(syscall.MS_BIND | syscall.MS_REMOUNT | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC)
	if !spec.Privileged {
		flags |= syscall.MS_RDONLY
	}
	if err := syscall.Mount("", target, "", flags, ""); err != nil {
		logf("remounting /sys/fs/cgroup: %v", err)
	}
	for _, m := range spec.Mounts {
		if m.Kind != guestspec.MountCgroup {
			continue
		}
		target, err := resolveIn(m.Target)
		if err == nil {
			err = syscall.Mount(containerCgroupDir, target, "", syscall.MS_BIND, "")
		}
		if err != nil {
			logf("binding the container's cgroup at %s: %v", m.Target, err)
			continue
		}
		flags := uintptr(syscall.MS_BIND | syscall.MS_REMOUNT | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC)
		if m.ReadOnly {
			flags |= syscall.MS_RDONLY
		}
		if err := syscall.Mount("", target, "", flags, ""); err != nil {
			logf("remounting %s: %v", m.Target, err)
		}
	}
}

// enableControllers enables delegatedControllers in a subtree_control
// file, each that the kernel has.
func enableControllers(file string) {
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		logf("opening %s: %v", file, err)
		return
	}
	defer f.Close()
	for _, c := range delegatedControllers {
		if _, err := f.Write([]byte("+" + c)); err != nil {
			debugf("enabling the %s controller: %v", c, err)
		}
	}
}

// unshareFlags are those the container process starts with: a cgroup
// namespace of its own, rooted at the container's cgroup, which it is
// cloned into before it unshares.
func (g *containerCgroup) unshareFlags() uintptr {
	if g == nil || initCgroupNS == nil {
		return 0
	}
	return syscall.CLONE_NEWCGROUP
}

// initPidNS is init's own PID namespace, which a thread that has entered
// the container's to start an exec goes back to.
var initPidNS = sync.OnceValues(func() (*os.File, error) { return os.Open("/proc/self/ns/pid") })

// forkExec starts an exec's process in the container, held to c: in its
// PID and mount namespaces, which it cannot start without; in its cgroup,
// or, once the container has cgroups of its own below it, as docker:dind
// makes them, in its main process's, as runc does, since a cgroup that
// delegates controllers takes no processes; and in its cgroup namespace.
func (g *containerCgroup) forkExec(c confinement, exe string, args []string, attr *syscall.ProcAttr) (int, error) {
	g.procAttr(attr.Sys)
	main := mainPid.Load()
	if main == 0 {
		return 0, errors.New("the container's process has not started")
	}
	initPid, err := initPidNS()
	if err != nil {
		return 0, fmt.Errorf("opening init's PID namespace: %w", err)
	}
	ns := func(kind string) (*os.File, error) { return os.Open(fmt.Sprintf("/proc/%d/ns/%s", main, kind)) }
	pidNS, err := ns("pid")
	if err != nil {
		return 0, fmt.Errorf("opening the container's PID namespace: %w", err)
	}
	defer pidNS.Close()
	mntNS, err := ns("mnt")
	if err != nil {
		return 0, fmt.Errorf("opening the container's mount namespace: %w", err)
	}
	defer mntNS.Close()
	c.mntns = int(mntNS.Fd())
	var cgroupNS *os.File
	if g != nil && initCgroupNS != nil {
		if cgroupNS, err = ns("cgroup"); err != nil {
			logf("opening the container's cgroup namespace: %v", err)
		} else {
			defer cgroupNS.Close()
		}
	}
	// The PID and cgroup namespaces are the thread's, for those of the
	// processes it starts: they go back to init's before the thread is let
	// go, or die with the goroutine.
	runtime.LockOSThread()
	if err := unix.Setns(int(pidNS.Fd()), unix.CLONE_NEWPID); err != nil {
		runtime.UnlockOSThread()
		return 0, fmt.Errorf("entering the container's PID namespace: %w", err)
	}
	restore := func() {
		if unix.Setns(int(initPid.Fd()), unix.CLONE_NEWPID) != nil {
			return
		}
		if cgroupNS != nil && unix.Setns(int(initCgroupNS.Fd()), unix.CLONE_NEWCGROUP) != nil {
			return
		}
		runtime.UnlockOSThread()
	}
	defer restore()
	if cgroupNS != nil {
		if err := unix.Setns(int(cgroupNS.Fd()), unix.CLONE_NEWCGROUP); err != nil {
			logf("entering the container's cgroup namespace: %v", err)
			cgroupNS = nil
		}
	}
	pid, err := c.forkExec(exe, args, attr)
	if errors.Is(err, syscall.EBUSY) && g != nil && cgroupNS != nil {
		if dir, derr := g.processDir(main); derr == nil {
			attr.Sys.CgroupFD = int(dir.Fd())
			pid, err = c.forkExec(exe, args, attr)
			dir.Close()
		} else {
			logf("finding the container process's cgroup: %v", derr)
		}
	}
	return pid, err
}

// processDir opens the cgroup of process pid, which is in the container's,
// from the calling thread, which is in the container's cgroup namespace:
// /proc gives its path from the container's cgroup.
func (g *containerCgroup) processDir(pid int32) (*os.File, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return nil, err
	}
	rel, ok := unifiedPath(data)
	if !ok {
		return nil, fmt.Errorf("no cgroup v2 path in %q", data)
	}
	if rel == "" {
		return nil, errors.New("the container process is in the container's cgroup, which takes no processes")
	}
	fd, err := unix.Openat(int(g.dir.Fd()), rel, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), rel), nil
}

// unifiedPath is the cgroup v2 path in /proc/PID/cgroup, without its
// leading slash: empty for the namespace's root.
func unifiedPath(data []byte) (string, bool) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		if p, ok := bytes.CutPrefix(line, []byte("0::")); ok {
			return string(bytes.TrimPrefix(p, []byte("/"))), true
		}
	}
	return "", false
}

// cpuPeriod is the period of a container's CPU quota, in microseconds, as
// Docker's is.
const cpuPeriod = 100000

// setLimits limits the container's processes as l says, all that it does
// not limit being without one. It changes nothing if the kernel lacks a
// controller it needs.
func (g *containerCgroup) setLimits(l guestspec.Limits) error {
	if g == nil {
		return errors.New("the container has no cgroup of its own, so its processes cannot be limited")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	cpu, pids := "max", "max"
	if l.NanoCPUs > 0 {
		cpu = strconv.FormatInt(max(l.NanoCPUs/(1e9/cpuPeriod), 1000), 10)
	}
	if l.PidsLimit > 0 {
		pids = strconv.FormatInt(l.PidsLimit, 10)
	}
	// No CPU set is every CPU the guest has: cgroup v2 refuses an empty
	// one to a cgroup with processes.
	cpus := l.CPUs
	if cpus == "" {
		if b, err := os.ReadFile("/sys/devices/system/cpu/online"); err == nil {
			cpus = string(bytes.TrimSpace(b))
		}
	}
	var files []*os.File
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	type setting struct {
		controller, file, value string
		limited                 bool
	}
	settings := []setting{
		{"cpu", "cpu.max", fmt.Sprintf("%s %d", cpu, cpuPeriod), l.NanoCPUs > 0},
		{"pids", "pids.max", pids, l.PidsLimit > 0},
		{"cpuset", "cpuset.cpus", cpus, l.CPUs != ""},
	}
	if l.Memory > 0 {
		// Only in a guest that grows: in any other the container has the
		// guest's memory, and needs no limit.
		settings = append(settings, setting{"memory", "memory.max", strconv.FormatUint(l.Memory, 10), true})
	}
	var values []string
	for _, s := range settings {
		f, err := g.open(s.controller, s.file, s.limited)
		if err != nil {
			return err
		}
		if f != nil {
			files, values = append(files, f), append(values, s.value)
		}
	}
	for i, f := range files {
		if _, err := f.WriteString(values[i]); err != nil {
			return fmt.Errorf("writing %s to %s: %w", values[i], f.Name(), err)
		}
	}
	if l.Memory > 0 {
		setGrowLimit(l.Memory)
	}
	return nil
}

// open opens the container's cgroup's file for writing, and enables the
// controller the file is of first, if it must. Without enable, the file is
// nil if the controller is not there: there is no limit to take away.
func (g *containerCgroup) open(controller, file string, enable bool) (*os.File, error) {
	open := func() (*os.File, error) {
		fd, err := unix.Openat(int(g.dir.Fd()), file, unix.O_WRONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), file), nil
	}
	f, err := open()
	if !errors.Is(err, os.ErrNotExist) || !enable {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return f, err
	}
	if len(g.controls) == 0 {
		return nil, fmt.Errorf("the guest's cgroups cannot have the %s controller", controller)
	}
	for _, c := range g.controls {
		if _, err := c.Write([]byte("+" + controller)); err != nil {
			return nil, fmt.Errorf("enabling the %s controller, which the guest's kernel may lack: %w", controller, err)
		}
	}
	return open()
}

// freezeTimeout bounds how long init waits for the kernel to freeze or
// thaw every process in the cgroup.
const freezeTimeout = 10 * time.Second

// setFrozen freezes or thaws the container's processes, and returns once
// the kernel says they are.
func (g *containerCgroup) setFrozen(frozen bool) error {
	if g == nil {
		return errors.New("the container has no cgroup of its own, so it cannot be paused")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	value := []byte("0")
	if frozen {
		value = []byte("1")
	}
	if _, err := g.freeze.WriteAt(value, 0); err != nil {
		return fmt.Errorf("writing cgroup.freeze: %w", err)
	}
	want := append([]byte("frozen "), value...)
	deadline := time.Now().Add(freezeTimeout)
	for {
		data, err := read(g.events)
		if err != nil {
			return fmt.Errorf("reading cgroup.events: %w", err)
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			if bytes.Equal(line, want) {
				return nil
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			what := "thawed"
			if frozen {
				what = "frozen"
			}
			return fmt.Errorf("the container's processes were not %s after %v", what, freezeTimeout)
		}
		// cgroup.events wakes pollers with POLLPRI when it changes.
		fds := []unix.PollFd{{Fd: int32(g.events.Fd()), Events: unix.POLLPRI}}
		if _, err := unix.Poll(fds, int(min(left, 100*time.Millisecond)/time.Millisecond)); err != nil && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("polling cgroup.events: %w", err)
		}
	}
}
