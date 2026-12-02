package vmm

import (
	"testing"

	"github.com/quasidock/runwhp/internal/virtio"
)

// File systems and disks a guest writes to get a queue for each vCPU, up to
// 16, and layers one.
func TestSpreadQueues(t *testing.T) {
	for _, c := range []struct{ cpus, want int }{{0, 1}, {1, 1}, {4, 4}, {64, 16}} {
		layer, rw, fs := &virtio.Blk{ReadOnly: true}, &virtio.Blk{}, &virtio.Fs{}
		spreadQueues([]virtio.Device{&virtio.Console{}, layer, rw, fs}, c.cpus)
		if layer.NumQueues() != 1 || rw.NumQueues() != c.want || fs.NumQueues() != 1+c.want {
			t.Errorf("%d vCPUs: %d, %d and %d queues, want 1, %d and %d", c.cpus, layer.NumQueues(), rw.NumQueues(), fs.NumQueues(), c.want, 1+c.want)
		}
		if multi := c.want > 1; rw.QueueVectors() != multi || fs.QueueVectors() != multi || layer.QueueVectors() {
			t.Errorf("%d vCPUs: vectors for each queue: layer %v, disk %v, fs %v", c.cpus, layer.QueueVectors(), rw.QueueVectors(), fs.QueueVectors())
		}
	}
}
