package guestproc

import "syscall"

// Signal is the system's number for a signal the host names by Linux's.
func Signal(n int) syscall.Signal { return syscall.Signal(freebsdSignal(n)) }
