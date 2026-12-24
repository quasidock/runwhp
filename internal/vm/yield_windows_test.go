package vm

import (
	"runtime"
	"sync"
	"testing"

	"golang.org/x/sys/windows"
)

// TestSetLow lowers the threads that run vCPUs, those that begin later
// among them, and gives each its own priority back as it is done.
func TestSetLow(t *testing.T) {
	get := kernel32.NewProc("GetThreadPriority")
	priority := func() int { r, _, _ := get.Call(uintptr(windows.CurrentThread())); return int(int32(r)) }
	p := &pinning{threads: make([]pinnedThread, 2)}
	step := [4]chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
	var wg, begun sync.WaitGroup
	begun.Add(1)
	want := func(when string, w int) {
		t.Helper()
		if got := priority(); got != w {
			t.Errorf("%s: priority %d, want %d", when, got, w)
		}
	}
	wg.Go(func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		unpin := p.pin(0, t.Logf)
		want("at first", 0)
		begun.Done()
		<-step[0]
		want("lowered", -1)
		unpin()
		want("done", 0)
		close(step[1])
	})
	begun.Wait()
	if err := p.setLow(true); err != nil {
		t.Fatal(err)
	}
	close(step[0])
	<-step[1]
	begun.Add(1)
	wg.Go(func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer p.pin(1, t.Logf)()
		want("begun later", -1)
		begun.Done()
		<-step[2]
		want("raised again", 0)
	})
	begun.Wait()
	if err := p.setLow(false); err != nil {
		t.Fatal(err)
	}
	close(step[2])
	wg.Wait()
}
