//go:build windows

// Hostperf writes how busy the host is, and what memory it has left, to
// standard output, a line of CSV every 2 s until it is ended: matrix.sh
// keeps it beside the tests' results, to look at when something stalled.
// For every line, late is how many ms past its time it came.
package main

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32        = windows.NewLazySystemDLL("kernel32.dll")
	getSystemTimes  = kernel32.NewProc("GetSystemTimes")
	performanceInfo = kernel32.NewProc("K32GetPerformanceInfo")
)

func main() {
	const every = 2 * time.Second
	fmt.Println("time,cpu %,available MiB,commit MiB,commit limit MiB,processes,threads,late ms")
	idle, all := systemTimes()
	for next := time.Now().Add(every); ; next = next.Add(every) {
		time.Sleep(time.Until(next))
		late := time.Since(next)
		i, a := systemTimes()
		busy := 0.0
		if a > all {
			busy = 100 - 100*float64(i-idle)/float64(a-all)
		}
		idle, all = i, a
		// PERFORMANCE_INFORMATION, in pages
		var p struct {
			size                                                          uint32
			commit, limit, peak, phys, avail, cache, kernel, paged, nonpg uintptr
			page                                                          uintptr
			handles, processes, threads                                   uint32
		}
		p.size = uint32(unsafe.Sizeof(p))
		performanceInfo.Call(uintptr(unsafe.Pointer(&p)), uintptr(p.size))
		mib := func(pages uintptr) uintptr { return pages * p.page >> 20 }
		fmt.Printf("%s,%.0f,%d,%d,%d,%d,%d,%d\n", time.Now().Format("15:04:05"), busy, mib(p.avail), mib(p.commit), mib(p.limit), p.processes, p.threads, late.Milliseconds())
		if time.Since(next) > every { // the host was asleep, or starved
			next = time.Now()
		}
	}
}

// systemTimes are how long the processors have been idle, and been there.
func systemTimes() (idle, all uint64) {
	var i, k, u windows.Filetime
	getSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	n := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return n(i), n(k) + n(u)
}
