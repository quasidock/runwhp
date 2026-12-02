package virtio

import (
	"testing"
	"time"
)

// parallelDev is a ParallelDevice with two queues that notes the kicks it
// gets.
type parallelDev struct{ kicked chan int }

func (d *parallelDev) DeviceID() uint32           { return 26 }
func (d *parallelDev) Features() uint64           { return FeatVersion1 }
func (d *parallelDev) Config() []byte             { return nil }
func (d *parallelDev) NumQueues() int             { return 2 }
func (d *parallelDev) Notify(_ *Transport, q int) { d.kicked <- q }
func (d *parallelDev) Reset()                     {}
func (d *parallelDev) ParallelQueues()            {}

// A ParallelDevice's queue is worked on while another is held, and Do waits
// for them all.
func TestParallelQueues(t *testing.T) {
	dev := &parallelDev{kicked: make(chan int, 2)}
	d := newDriver(t, dev)
	held, release := make(chan bool), make(chan bool)
	go d.tr.DoQueue(0, func() {
		held <- true
		<-release
	})
	<-held
	d.tr.notify(1)
	if q := <-dev.kicked; q != 1 {
		t.Fatalf("kicked queue %d, want 1", q)
	}

	whole := make(chan bool)
	go d.tr.Do(func() { close(whole) })
	select {
	case <-whole:
		t.Fatal("Do ran while a queue was held")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-whole

	d.tr.Close()
	if d.tr.DoQueue(1, func() { t.Error("DoQueue ran on a closed transport") }) {
		t.Error("DoQueue reports having run on a closed transport")
	}
}
