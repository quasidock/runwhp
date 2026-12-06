package fstrace

import (
	"syscall"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	procQPC  = kernel32.NewProc("QueryPerformanceCounter")
	freq     = func() int64 {
		var f int64
		syscall.SyscallN(kernel32.NewProc("QueryPerformanceFrequency").Addr(), uintptr(unsafe.Pointer(&f)))
		return f
	}()
)

// tick is the performance counter in nanoseconds: Go's clock on Windows
// moves in steps of about half a millisecond.
func tick() int64 {
	var c int64
	syscall.SyscallN(procQPC.Addr(), uintptr(unsafe.Pointer(&c)))
	return c/freq*1e9 + c%freq*1e9/freq
}
