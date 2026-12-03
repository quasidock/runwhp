//go:build windows

package main

import (
	"io"
	"sync"
	"testing"
	"time"
)

// TestLockedWriterFirstWrites writes two streams' first bytes at once, as a
// process does that says something on stdout and stderr: each write returns.
func TestLockedWriterFirstWrites(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20000 {
			l := &lockedWriter{w: io.Discard}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					<-start
					l.Write([]byte("x"))
				})
			}
			close(start)
			wg.Wait()
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a write never returned")
	}
}
