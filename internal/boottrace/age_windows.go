package boottrace

import (
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	procQPC  = kernel32.NewProc("QueryPerformanceCounter")
	procQPF  = kernel32.NewProc("QueryPerformanceFrequency")
	qpcFreq  int64
	qpc0     int64
)

// The performance counter, as Go's own monotonic clock on Windows moves
// in steps of half a millisecond.
func qpc() int64 {
	var c int64
	syscall.SyscallN(procQPC.Addr(), uintptr(unsafe.Pointer(&c)))
	return c
}

// processAge is how long ago the process was created, read with the
// system's precise clock, as the process's creation time is, and starts
// the clock that since reads.
func processAge() time.Duration {
	if !On {
		return 0
	}
	syscall.SyscallN(procQPF.Addr(), uintptr(unsafe.Pointer(&qpcFreq)))
	qpc0 = qpc()
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	var now windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&now)
	return time.Duration(now.Nanoseconds() - creation.Nanoseconds())
}

// since is the time since processAge was called.
func since() time.Duration {
	if qpcFreq == 0 {
		return 0
	}
	d := qpc() - qpc0
	return time.Duration(d/qpcFreq)*time.Second + time.Duration(d%qpcFreq*int64(time.Second)/qpcFreq)
}
