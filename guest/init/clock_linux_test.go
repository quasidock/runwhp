//go:build linux

package main

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// TestWaitClock checks that the process waits for the host's first time,
// and starts without it once the wait is over.
func TestWaitClock(t *testing.T) {
	c := newController(false)
	if _, ok := c.waitClock(20 * time.Millisecond); ok {
		t.Fatal("the clock was set before any time came")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go c.listen(r)
	go func() {
		time.Sleep(30 * time.Millisecond)
		// The host's time as it is now, which leaves the clock alone.
		fmt.Fprintf(w, "{\"time\":%d}\n", time.Now().UnixNano())
		w.Close()
	}()
	took, ok := c.waitClock(5 * time.Second)
	if !ok || took < 20*time.Millisecond || took > 2*time.Second {
		t.Errorf("waited %v, set %v", took, ok)
	}
	if _, ok := c.waitClock(0); !ok {
		t.Error("a second wait did not return at once")
	}
}
