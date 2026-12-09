package vmm

import (
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/virtio"
)

// File systems, disks a guest writes to and the layers' disk get a queue for
// each vCPU, up to 16, and a layer on a disk of its own one.
func TestSpreadQueues(t *testing.T) {
	for _, c := range []struct{ cpus, want int }{{0, 1}, {1, 1}, {4, 4}, {64, 16}} {
		layer, rw, fs := &virtio.Blk{ReadOnly: true, Serial: "layer0"}, &virtio.Blk{}, &virtio.Fs{}
		layers := &virtio.Blk{ReadOnly: true, Serial: guestspec.LayersSerial}
		spreadQueues([]virtio.Device{&virtio.Console{}, layer, layers, rw, fs}, c.cpus)
		if layer.NumQueues() != 1 || layers.NumQueues() != c.want || rw.NumQueues() != c.want || fs.NumQueues() != 1+c.want {
			t.Errorf("%d vCPUs: %d, %d, %d and %d queues, want 1, %d, %d and %d", c.cpus, layer.NumQueues(), layers.NumQueues(), rw.NumQueues(), fs.NumQueues(), c.want, c.want, 1+c.want)
		}
		if multi := c.want > 1; layers.QueueVectors() != multi || rw.QueueVectors() != multi || fs.QueueVectors() != multi || layer.QueueVectors() {
			t.Errorf("%d vCPUs: vectors for each queue: layer %v, layers %v, disk %v, fs %v", c.cpus, layer.QueueVectors(), layers.QueueVectors(), rw.QueueVectors(), fs.QueueVectors())
		}
	}
}
