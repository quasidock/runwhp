package buildcache

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestLockVolume holds a volume from two stores of one directory, as two
// builds do: the second waits, says so once, and has it once the first lets
// go; a wait ends with its context; other volumes are free meanwhile.
func TestLockVolume(t *testing.T) {
	dir := t.TempDir()
	a, b := Open(dir), Open(dir)
	release, err := a.LockVolume(context.Background(), "cache-1", func() { t.Error("waited for a free volume") })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := b.TryLockVolume("cache-1"); ok || err != nil {
		t.Fatalf("a held volume was taken: %v, %v", ok, err)
	}
	other, ok, err := b.TryLockVolume("cache-2")
	if !ok || err != nil {
		t.Fatalf("another volume: %v, %v", ok, err)
	}
	other()

	ctx, cancel := context.WithCancel(context.Background())
	waits := 0
	if _, err := b.LockVolume(ctx, "cache-1", func() { waits++; cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("a wait whose context ended: %v", err)
	}
	if waits != 1 {
		t.Errorf("told of the wait %d times, want once", waits)
	}

	waiting, got := make(chan struct{}), make(chan error, 1)
	go func() {
		r, err := b.LockVolume(context.Background(), "cache-1", func() { close(waiting) })
		if err == nil {
			r()
		}
		got <- err
	}()
	<-waiting
	select {
	case err := <-got:
		t.Fatalf("the second build did not wait: %v", err)
	case <-time.After(3 * lockPoll):
	}
	release()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}
