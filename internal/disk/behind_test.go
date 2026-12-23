package disk

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// counted is a disk that counts its flushes, and the writes before the last.
type counted struct {
	mu                    sync.Mutex
	writes, flushes, kept int
	fail                  error
	hold                  chan struct{} // if set, a flush waits for it
}

func (c *counted) ReadAt(p []byte, off int64) (int, error) { return len(p), nil }

func (c *counted) WriteAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	return len(p), nil
}

func (c *counted) Sync() error {
	if c.hold != nil {
		<-c.hold
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushes++
	if c.fail == nil {
		c.kept = c.writes
	}
	return c.fail
}

func TestBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &counted{}
		var failures int
		b := NewBehind(d, time.Second, func(error) { failures++ })
		want := func(when string, flushes, kept int) {
			t.Helper()
			synctest.Wait()
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.flushes != flushes || d.kept != kept {
				t.Errorf("%s: %d flushes and %d writes kept, want %d and %d", when, d.flushes, d.kept, flushes, kept)
			}
		}
		time.Sleep(time.Minute)
		want("nothing written", 0, 0)
		for range 100 {
			b.WriteAt(make([]byte, 512), 0)
			time.Sleep(time.Millisecond)
		}
		want("at once", 0, 0)
		time.Sleep(time.Second)
		want("a second later", 1, 100)
		time.Sleep(time.Minute)
		want("idle again", 1, 100)

		// A flush that fails is tried again.
		d.fail = errors.New("no")
		b.WriteAt(make([]byte, 512), 0)
		time.Sleep(2500 * time.Millisecond)
		want("failing", 3, 100)
		if failures != 2 {
			t.Errorf("%d failures told, want 2", failures)
		}
		d.fail = nil
		time.Sleep(time.Second)
		want("well again", 4, 101)

		// The end flushes what is left, and is the last.
		b.WriteAt(make([]byte, 512), 0)
		if err := b.Close(); err != nil {
			t.Error(err)
		}
		want("closed", 5, 102)
		b.WriteAt(make([]byte, 512), 0)
		time.Sleep(time.Minute)
		want("after it", 5, 102)

		d = &counted{}
		b = NewBehind(d, time.Second, nil)
		b.Close()
		want("closed unused", 0, 0)

		// A write does not wait for a flush under way, and has one of its own.
		d = &counted{hold: make(chan struct{})}
		b = NewBehind(d, time.Second, nil)
		b.WriteAt(make([]byte, 512), 0)
		time.Sleep(2 * time.Second)
		start := time.Now()
		b.WriteAt(make([]byte, 512), 0)
		if time.Since(start) != 0 {
			t.Error("a write waited for a flush")
		}
		close(d.hold)
		time.Sleep(2 * time.Second)
		want("written meanwhile", 2, 2)
		b.Close()
	})
}
