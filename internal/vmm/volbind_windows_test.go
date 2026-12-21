//go:build windows

package vmm

import (
	"reflect"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// TestBoundMounts: a bind-backed volume's mounts become bind mounts of its
// share, filled from the image unless nocopy says not, read-only if the
// volume is; the other volumes' stay as they are.
func TestBoundMounts(t *testing.T) {
	s := &containerStorage{bound: []boundVolume{{index: 1, share: container.Share{Path: `C:\b`, ReadOnly: true}, shareIndex: 2}}}
	in := []guestspec.Mount{
		{Kind: guestspec.MountVolume, Target: "/a", Volume: 0, Name: "a"},
		{Kind: guestspec.MountVolume, Target: "/b", Volume: 1, Name: "b"},
		{Kind: guestspec.MountVolume, Target: "/b2", Volume: 1, Name: "b", NoCopy: true},
		{Kind: guestspec.MountBind, Target: "/h", Share: 0},
	}
	want := []guestspec.Mount{
		in[0],
		{Kind: guestspec.MountBind, Target: "/b", Share: 2, Volume: 1, Name: "b", ReadOnly: true, CopyUp: true},
		{Kind: guestspec.MountBind, Target: "/b2", Share: 2, Volume: 1, Name: "b", ReadOnly: true, NoCopy: true},
		in[3],
	}
	if got := s.mounts(in); !reflect.DeepEqual(got, want) {
		t.Errorf("mounts:\n%+v\nwant\n%+v", got, want)
	}
	if in[1].Kind != guestspec.MountVolume {
		t.Error("mounts changed the container's own")
	}
	if got := s.boundIndexes(); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("boundIndexes: %v", got)
	}
	if got := volumeTarget(in, 1); got != "/b" {
		t.Errorf("volumeTarget: %q", got)
	}
}
