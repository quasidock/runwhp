package vmm

import (
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/virtio"
)

func TestStorageRenameFor(t *testing.T) {
	mk := func() (*containerStorage, *virtio.Blk, *virtio.Blk, *virtio.Fs, *virtio.Fs) {
		layers := &virtio.Blk{Serial: guestspec.LayersSerial}
		scratch := &virtio.Blk{Serial: guestspec.ScratchSerial}
		share := &virtio.Fs{Tag: guestspec.FSTag}
		vol := &virtio.Fs{Tag: guestspec.VolumeFSTag(2)}
		return &containerStorage{fs: []virtio.Device{share}, layers: []virtio.Device{layers}, scratch: scratch, volumes: []virtio.Device{vol}}, layers, scratch, share, vol
	}
	s, layers, scratch, share, vol := mk()
	s.renameFor(0)
	if layers.Serial != guestspec.LayersSerial || share.Tag != guestspec.FSTag {
		t.Errorf("the guest's own container's: %q %q", layers.Serial, share.Tag)
	}
	s, layers, scratch, share, vol = mk()
	s.renameFor(7)
	for got, want := range map[string]string{
		layers.Serial:  guestspec.MemberSerial(7, guestspec.LayersSerial),
		scratch.Serial: guestspec.MemberSerial(7, guestspec.ScratchSerial),
		share.Tag:      guestspec.MemberFSTag(7, guestspec.FSTag),
		vol.Tag:        guestspec.MemberFSTag(7, guestspec.VolumeFSTag(2)),
	} {
		if got != want || got == "" {
			t.Errorf("member 7: %q, want %q", got, want)
		}
	}
}
