//go:build windows

// Hostperf writes how busy the host is, and what memory it has left, to
// standard output, a line of CSV every 2 s until it is ended: matrix.sh
// keeps it beside the tests' results, to look at when something stalled.
// For every line, late is how many ms past its time it came, and disk the
// longest that a small write to the file it is given, and its flush, took
// or has taken so far, of one a second: some ms, unless the disk stands
// still.
//
//	hostperf FILE
package main

import (
	"fmt"
	"os"
	"sync"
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
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: hostperf FILE")
		os.Exit(2)
	}
	f, err := os.Create(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostperf:", err)
		os.Exit(1)
	}
	var d disk
	go d.probe(f)
	fmt.Println("time,cpu %,available MiB,commit MiB,commit limit MiB,processes,threads,late ms,disk ms")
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
		fmt.Printf("%s,%.0f,%d,%d,%d,%d,%d,%d,%d\n", time.Now().Format("15:04:05"), busy, mib(p.avail), mib(p.commit), mib(p.limit), p.processes, p.threads, late.Milliseconds(), d.longest().Milliseconds())
		if time.Since(next) > every { // the host was asleep, or starved
			next = time.Now()
		}
	}
}

// disk times writes to a disk.
type disk struct {
	mu    sync.Mutex
	since time.Time     // when the write under way began, if one is
	max   time.Duration // the longest ended since longest was last asked
}

// probe writes to f and flushes it, once a second.
func (d *disk) probe(f *os.File) {
	b := make([]byte, 4096)
	for ; ; time.Sleep(time.Second) {
		start := time.Now()
		d.mu.Lock()
		d.since = start
		d.mu.Unlock()
		_, err := f.WriteAt(b, 0)
		if err == nil {
			err = f.Sync()
		}
		d.mu.Lock()
		d.max, d.since = max(d.max, time.Since(start)), time.Time{}
		d.mu.Unlock()
		if err != nil {
			fmt.Fprintln(os.Stderr, "hostperf:", err)
			return
		}
	}
}

// longest is the longest a write took since it was last asked, one under
// way included.
func (d *disk) longest() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.max
	if !d.since.IsZero() {
		l = max(l, time.Since(d.since))
	}
	d.max = 0
	return l
}

// systemTimes are how long the processors have been idle, and been there.
func systemTimes() (idle, all uint64) {
	var i, k, u windows.Filetime
	getSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	n := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return n(i), n(k) + n(u)
}
