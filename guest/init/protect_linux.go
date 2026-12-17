//go:build linux

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// protectInit keeps init running whatever signals reach it.
//
// The container's processes run in PID namespaces of their own, below
// init's, so neither they nor the reboot call reach init: reboot -f, halt
// -f and poweroff -f in a container with CAP_SYS_BOOT end its PID 1, as
// in Docker, and not the VM. But a signal sent to init by mistake, the
// host's or a helper's, is taken and dropped: unhandled, SIGTERM would end
// init, and the kernel would panic. They are handled rather than ignored,
// because an ignored signal stays ignored across exec.
func protectInit() {
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGPWR)
	go func() {
		for sig := range sigs {
			debugf("ignored %v sent to init", sig)
		}
	}()
}
