//go:build linux

package main

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// startExecServer listens for runwhp exec, or returns nil if the kernel has
// no vsock. Nothing in the container can reach the server: the kernel has no
// vsock loopback, so only the host can connect.
func startExecServer(spec *guestspec.Spec) *guestproc.ExecServer {
	fd, err := listenVsock(port(guestspec.ExecPort))
	if err != nil {
		logf("runwhp exec is not available: vsock: %v", err)
		return nil
	}
	s := &guestproc.ExecServer{Spec: spec, Root: root, Children: children, Terminal: terminals(),
		Start: func(ex *guestspec.Exec, exe string, attr *syscall.ProcAttr) (int, error) {
			held := confinementOf(spec)
			if ex.Caps != nil {
				held.caps = ex.Caps
			}
			if ex.NoNewPrivileges != nil {
				held.noNewPrivileges = *ex.NoNewPrivileges
			}
			if ex.Privileged {
				held.caps = nil
			}
			return cgroup.forkExec(held, exe, ex.Args, attr)
		}}
	s.Serve(func() (*os.File, error) {
		for {
			nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
				continue
			}
			if err != nil {
				return nil, err
			}
			return os.NewFile(uintptr(nfd), "vsock"), nil
		}
	})
	return s
}
