//go:build linux

package main

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// runProcess starts the container process, once enterRoot has made the
// overlay the root, waits for it, kills whatever it left behind, and waits
// for the last of its output to reach the ports.
func runProcess(spec *guestspec.Spec, user passwd.User, ports map[string]*os.File, ctl *controller, mem *memFiles) (guestspec.Status, error) {
	if len(spec.Args) == 0 {
		return guestspec.Status{}, fail(guestspec.ExitRuntime, "no command specified")
	}
	if spec.WaitStart {
		ctl.send(guestspec.Event{Ready: true})
		debugf("ready; waiting for the host to start the process")
		if sig := ctl.waitStart(); sig != 0 {
			debugf("ended by signal %d before it started", sig)
			return guestspec.Status{Exit: guestspec.ExitSignalBase + sig}, nil
		}
	}
	if spec.ClockSync {
		// The time is on its way as the control port opens, but on its own
		// goroutine: the process must not read the clock before it is set.
		if took, ok := ctl.waitClock(clockWait); ok {
			debugf("clock set from the host's after waiting %v", took)
		} else {
			logf("no time from the host within %v; starting with the boot clock", clockWait)
		}
	}

	stamp("clock set")
	env := guestproc.Env(spec.Env, spec.Hostname, user, spec.TTY)

	cwd := spec.Cwd
	if cwd == "" {
		cwd = "/"
	}
	if !path.IsAbs(cwd) {
		return guestspec.Status{}, fail(guestspec.ExitRuntime, "working directory %q is not absolute", cwd)
	}
	if err := os.MkdirAll(filepath.Join(root, cwd), 0o755); err != nil {
		return guestspec.Status{}, fail(guestspec.ExitRuntime, "creating working directory %s: %v", cwd, err)
	}

	exe, err := guestproc.LookPath(root, spec.Args[0], cwd, guestproc.LookupEnv(env, "PATH"))
	if err != nil {
		return guestspec.Status{}, err
	}
	args := spec.Args
	if spec.Init {
		// --init's PID 1 runs the command, as Docker's tini does.
		exe, args = dockerInitPath, append([]string{dockerInitPath, "--"}, spec.Args...)
	}

	if spec.Limits != nil {
		if err := cgroup.setLimits(*spec.Limits); err != nil {
			return guestspec.Status{}, fail(guestspec.ExitRuntime, "limiting the container: %v", err)
		}
	}
	// In a guest that grows, memory.high is held before the process runs.
	stopGrowth := make(chan struct{})
	defer close(stopGrowth)
	go watchGrowth(ctl, mem, stopGrowth)
	stamp("limits set")
	waitHostNet()
	if err := waitConfinement(); err != nil {
		return guestspec.Status{}, fail(guestspec.ExitRuntime, "%v", err)
	}
	stamp("confined")
	if spec.ReadOnly {
		// Now that the working directory is there.
		if err := makeRootReadOnly(spec); err != nil {
			return guestspec.Status{}, err
		}
	}

	streams, err := guestproc.NewStdio(spec, ports, user.UID, terminals())
	if err != nil {
		return guestspec.Status{}, err
	}
	stamp("stdio made")
	ctl.setTerminal(streams.Master)
	attr := &syscall.ProcAttr{
		Dir:   cwd,
		Env:   env,
		Files: streams.FDs(),
		Sys: &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: user.UID, Gid: user.GID, Groups: user.Groups},
			Setsid:     true,
			Setctty:    spec.TTY,
			Ctty:       0,
		},
	}
	cgroup.procAttr(attr.Sys)
	// PID 1 of a PID namespace of its own, as Docker's is, with a mount
	// namespace for that namespace's /proc.
	attr.Sys.Cloneflags = syscall.CLONE_NEWPID | syscall.CLONE_NEWNS
	attr.Sys.Unshareflags = cgroup.unshareFlags()
	held := confinementOf(spec)
	held.mounts = containerMounts
	if spec.TTY {
		console, err := consoleMount(streams.Slave())
		if err != nil {
			return guestspec.Status{}, fail(guestspec.ExitRuntime, "making /dev/console: %v", err)
		}
		held.mounts = append(slices.Clip(held.mounts), console)
	}
	viewFD := -1
	if op, fd, ok := meminfoMount(); ok {
		held.mounts, viewFD = append(slices.Clip(held.mounts), op), fd
	}
	debugf("exec %q as %d:%d in %s (stdin %v, tty %v)", args, user.UID, user.GID, cwd, spec.Stdin, spec.TTY)
	pid, done, err := children.Start(func() (int, error) {
		return held.forkExec(exe, args, attr)
	})
	if viewFD >= 0 {
		syscall.Close(viewFD) // moved, or not to be
	}
	streams.Started(err)
	if err != nil {
		return guestspec.Status{}, guestproc.ExecFailure(spec.Args[0], err)
	}
	mainPid.Store(int32(pid))
	ctl.start(pid)
	stamp(guestspec.StampStarted)
	ctl.send(guestspec.Event{Started: true, Pid: pid})
	execs := startExecServer(spec)
	stopReclaim := make(chan struct{})
	reclaimed := make(chan struct{})
	go func() {
		defer close(reclaimed)
		if !asMember { // the guest's page cache is init's
			mem.reclaimLoop(spec.Reclaim, stopReclaim)
		}
	}()

	status := guestspec.Status{Exit: guestproc.ExitCode(<-done)}
	stamp("process ended")
	close(stopReclaim)
	<-reclaimed
	debugf("process exited with %d", status.Exit)
	ctl.exited()
	cleanUp()
	stamp("cleaned up")
	// From here on the output waits for no attached runwhp, only for the
	// log, or for the file, pipe or console of a run in the foreground.
	ctl.send(guestspec.Event{Ended: true})
	execs.Wait(2 * time.Second)
	if !streams.Wait(2 * time.Second) {
		logf("some process still has the container's output open; reporting without it")
	}
	stamp("output flushed")
	return status, nil
}

// consoleMount is the mount that makes /dev/console the container's
// terminal, whose slave is at pts, as runc binds it: in the container's
// mount namespace alone, over a file init makes for it in /dev.
func consoleMount(pts string) (mountOp, error) {
	f, err := os.OpenFile(filepath.Join(root, "dev/console"), os.O_CREATE|os.O_EXCL|os.O_RDONLY|syscall.O_CLOEXEC, 0o600)
	if err == nil {
		f.Close()
	} else if !errors.Is(err, os.ErrExist) {
		return mountOp{}, err
	}
	return mountOp{source: pts, target: "/dev/console", flags: syscall.MS_BIND}, nil
}

// cleanUp kills every remaining process and reaps them, so nothing is still
// writing to the console ports when the status goes out. The members end
// first, as their own inits end them, so that their storage is synced.
func cleanUp() {
	endMembers()
	syscall.Kill(-1, syscall.SIGKILL)
	if !children.WaitIdle(time.Now().Add(time.Second)) {
		logf("some processes did not exit after SIGKILL")
	}
}
