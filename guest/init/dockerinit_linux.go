//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// dockerInitName is the name runwhp-init answers to as --init's PID 1, and
// dockerInitPath where the container has it, bound read-only as Docker
// binds its docker-init, tini.
const (
	dockerInitName = "docker-init"
	dockerInitPath = "/sbin/docker-init"
)

// dockerInitMain is --init's PID 1, as tini is Docker's: it runs the
// command after "--", passes it the signals it gets, reaps every process
// left to it, and exits as the command does.
func dockerInitMain(args []string) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "docker-init: no command to run")
		os.Exit(1)
	}
	os.Exit(dockerInit(args))
}

// unforwarded are the signals tini leaves to their default actions rather
// than pass on: those a fault raises, and the terminal's stops, which it
// ignores.
var unforwarded = map[syscall.Signal]bool{
	syscall.SIGFPE: true, syscall.SIGILL: true, syscall.SIGSEGV: true, syscall.SIGBUS: true,
	syscall.SIGABRT: true, syscall.SIGTRAP: true, syscall.SIGSYS: true,
	syscall.SIGTTIN: true, syscall.SIGTTOU: true,
	// The Go runtime's own, to preempt its goroutines.
	syscall.SIGURG: true,
}

// dockerInit runs args in a process group of its own, the terminal's
// foreground one if fd 0 is a terminal, as tini does, and returns its exit
// status: 128 and the signal's number if a signal ended it, 127 or 126 if
// it could not be run.
func dockerInit(args []string) int {
	sigs := make(chan os.Signal, 64)
	signal.Notify(sigs)
	signal.Ignore(syscall.SIGTTIN, syscall.SIGTTOU)
	exe, err := exec.LookPath(args[0])
	if err == nil {
		_, tty := unix.IoctlGetTermios(0, unix.TCGETS)
		attr := &syscall.ProcAttr{
			Env:   os.Environ(),
			Files: []uintptr{0, 1, 2},
			Sys:   &syscall.SysProcAttr{Setpgid: true, Foreground: tty == nil},
		}
		// The reaper reaps what is left to PID 1, as it does for init.
		var pid int
		var done <-chan syscall.WaitStatus
		pid, done, err = children.start(func() (int, error) { return syscall.ForkExec(exe, args, attr) })
		if err == nil {
			return forward(pid, done, sigs)
		}
	}
	fmt.Fprintf(os.Stderr, "[FATAL tini (%d)] exec %s failed: %v\n", os.Getpid(), args[0], err)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
		return 127
	}
	return 126
}

// forward passes the signals that reach sigs on to pid until it ends, and
// returns its exit status.
func forward(pid int, done <-chan syscall.WaitStatus, sigs <-chan os.Signal) int {
	for {
		select {
		case ws := <-done:
			return exitCode(ws)
		case sig := <-sigs:
			if s, _ := sig.(syscall.Signal); s != syscall.SIGCHLD && !unforwarded[s] {
				syscall.Kill(pid, s)
			}
		}
	}
}
