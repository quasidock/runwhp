package fuse

import (
	"syscall"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procQPC        = kernel32.NewProc("QueryPerformanceCounter")
	procQPF        = kernel32.NewProc("QueryPerformanceFrequency")
	traceFrequency int64
)

// traceTick reads the performance counter, which every process on the host
// shares, so two processes' marks line up.
func traceTick() int64 {
	var c int64
	syscall.SyscallN(procQPC.Addr(), uintptr(unsafe.Pointer(&c)))
	return c
}

func traceFreq() int64 {
	if traceFrequency == 0 {
		syscall.SyscallN(procQPF.Addr(), uintptr(unsafe.Pointer(&traceFrequency)))
	}
	return traceFrequency
}
