//go:build windows

package procexit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// TestExit runs this test binary again to end with Exit, and finds its
// code, and what it wrote before, as os.Exit would leave them.
func TestExit(t *testing.T) {
	if os.Getenv("PROCEXIT_CHILD") == "1" {
		fmt.Fprint(os.Stdout, strings.Repeat("x", 1<<16)+"end\n")
		fmt.Fprint(os.Stderr, "err\n")
		defer fmt.Println("deferred") // as with os.Exit, never run
		Exit(7)
		return
	}
	for range 5 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestExit$")
		cmd.Env = append(os.Environ(), "PROCEXIT_CHILD=1")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 7 {
			t.Fatalf("child: %v, want exit 7", err)
		}
		if want := strings.Repeat("x", 1<<16) + "end\n"; string(out) != want || stderr.String() != "err\n" {
			t.Fatalf("child wrote %d bytes ending %q, stderr %q", len(out), out[max(0, len(out)-10):], stderr.String())
		}
	}
}

// TestExitStartingThreads ends children whose other goroutines are having
// the Go runtime start threads. Windows starts none in a process that is
// ending, and the runtime, which knows only of its own ExitProcess, wrote
// that it had failed to: containerd, which reads a shim's address from what
// its start command writes, stderr included, then read that as well.
func TestExitStartingThreads(t *testing.T) {
	if os.Getenv("PROCEXIT_CHILD") == "2" {
		// A goroutine that ends while locked to its thread ends the thread
		// too, so the runtime goes on starting new ones.
		for range 4 {
			go func() {
				for {
					done := make(chan struct{})
					go func() { runtime.LockOSThread(); close(done) }()
					<-done
				}
			}()
		}
		for range 100 {
			runtime.Gosched()
		}
		fmt.Print("address")
		Exit(0)
		return
	}
	const children, atOnce = 200, 8
	var mu sync.Mutex
	bad := 0
	var wg sync.WaitGroup
	for range atOnce {
		wg.Go(func() {
			for range children / atOnce {
				cmd := exec.Command(os.Args[0], "-test.run=^TestExitStartingThreads$")
				cmd.Env = append(os.Environ(), "PROCEXIT_CHILD=2")
				out, err := cmd.CombinedOutput()
				if err != nil || string(out) != "address" {
					mu.Lock()
					if bad++; bad == 1 {
						t.Errorf("a child wrote %q, %v; want only its address", out[:min(len(out), 300)], err)
					}
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if bad > 0 {
		t.Errorf("%d of %d children wrote more than their address, or failed", bad, children)
	}
}
