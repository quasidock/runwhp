package virtio

import (
	"context"
	"slices"
	"sync"
	"testing"
)

// vectorDriver is newDriver with a record of the messages the device sends.
func vectorDriver(t *testing.T, dev Device) (*driver, func() []uint32) {
	d := newDriver(t, dev)
	var mu sync.Mutex
	var sent []uint32
	d.pci.msix.deliver = func(_ uint64, data uint32) {
		mu.Lock()
		sent = append(sent, data)
		mu.Unlock()
	}
	return d, func() []uint32 {
		mu.Lock()
		defer mu.Unlock()
		out := sent
		sent = nil
		return out
	}
}

// A disk with several queues has a vector for each, answers on the queue that
// asked, and serves them side by side: one queue's slow read holds up no
// other.
func TestBlkQueues(t *testing.T) {
	const queues = 4
	file := newMemFile(64 * 512)
	for i := range file.data {
		file.data[i] = byte(i / 512)
	}
	file.block, file.blockAt = make(chan struct{}), 8*512
	dev := &Blk{File: file, Sectors: 64, Queues: queues}
	d, sent := vectorDriver(t, dev)
	if n := d.pci.Read(barDevice+34, 2); n != queues {
		t.Errorf("num_queues = %d, want %d", n, queues)
	}
	if dev.Features()&blkFeatMQ == 0 {
		t.Error("several queues, and VIRTIO_BLK_F_MQ is not offered")
	}
	if n := d.pci.msix.size(); n != 1+queues {
		t.Errorf("%d vectors, want one for each queue and one for configuration", n)
	}

	read := func(qi int, sector uint64) uint64 {
		hdr, data, st := d.alloc(16), d.alloc(512), d.alloc(1)
		le.PutUint32(d.mem[hdr:], blkIn)
		le.PutUint64(d.mem[hdr+8:], sector)
		d.add(qi, buf{hdr, 16, false}, buf{data, 512, true}, buf{st, 1, true})
		return data
	}
	slow := read(2, 8)
	done := make(chan struct{})
	go func() { // the vCPU that kicks serves the read, and waits for it
		d.kick(2)
		close(done)
	}()
	for qi := range queues {
		if qi == 2 {
			continue
		}
		data := read(qi, uint64(qi))
		d.kick(qi)
		if d.collectN(qi, 1); d.mem[data] != byte(qi) {
			t.Errorf("queue %d read %d", qi, d.mem[data])
		}
	}
	if got, want := sent(), []uint32{0x41, 0x42, 0x44}; !slices.Equal(got, want) {
		t.Errorf("messages %#x, want %#x: each queue's own", got, want)
	}
	close(file.block)
	<-done
	if d.collectN(2, 1); d.mem[slow] != 8 {
		t.Errorf("the slow read brought %d", d.mem[slow])
	}
	if got := sent(); !slices.Equal(got, []uint32{0x43}) {
		t.Errorf("messages %#x after the slow read, want 0x43", got)
	}
	if !dev.Drain(context.Background()) {
		t.Error("Drain failed")
	}
}

// Every queue is used at once, and the device reset meanwhile, for the race
// detector: no chain comes back twice, and none after the reset.
func TestBlkQueuesReset(t *testing.T) {
	const queues = 4
	dev := &Blk{File: newMemFile(64 * 512), Sectors: 64, Queues: queues}
	d := newDriver(t, dev)
	var wg sync.WaitGroup
	for qi := range queues {
		hdr, data, st := d.alloc(16), d.alloc(512), d.alloc(1)
		le.PutUint32(d.mem[hdr:], blkIn)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 8 { // the test driver's queues hold 16 descriptors
				d.add(qi, buf{hdr, 16, false}, buf{data, 512, true}, buf{st, 1, true})
				d.kick(qi)
			}
		}()
	}
	d.pci.Write(commonStatus, 1, 0)
	wg.Wait()
	if d.pci.Read(commonStatus, 1) != 0 {
		t.Error("the reset did not take")
	}
	if !dev.Drain(context.Background()) {
		t.Error("Drain failed")
	}
	for qi := range queues {
		if n := len(d.collect(qi)); n > 8 {
			t.Errorf("queue %d returned %d chains", qi, n)
		}
	}
}

func TestFsQueues(t *testing.T) {
	f := &Fs{Tag: "t", RequestQueues: 3, Handler: fsHandlerFunc(func(req []byte, reply [][]byte) uint32 {
		reply[0][0] = req[0] + 1
		return 1
	})}
	d, sent := vectorDriver(t, f)
	if n := d.pci.Read(barDevice+fsTagLen, 4); n != 3 {
		t.Errorf("num_request_queues = %d, want 3", n)
	}
	if f.NumQueues() != 4 || d.pci.msix.size() != 5 {
		t.Errorf("%d queues and %d vectors, want 4 and 5", f.NumQueues(), d.pci.msix.size())
	}
	for i := range 3 {
		qi := fsRequestQueue + i
		in, out := d.alloc(1), d.alloc(1)
		d.mem[in] = byte(10 * i)
		d.add(qi, buf{in, 1, false}, buf{out, 1, true})
		d.kick(qi)
		if d.collectN(qi, 1); d.mem[out] != byte(10*i+1) {
			t.Errorf("queue %d replied %d", qi, d.mem[out])
		}
		if got := sent(); !slices.Equal(got, []uint32{0x41 + uint32(qi)}) {
			t.Errorf("queue %d sent %#x", qi, got)
		}
	}
	if !f.Drain(context.Background()) {
		t.Error("Drain failed")
	}
}
