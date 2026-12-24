//go:build windows

package vmm

import (
	"context"

	"github.com/quasidock/runwhp/internal/container"
)

// Step is a guest booted for one step of a build, from the config of the
// state it builds on: no container record, lock or supervisor stands
// behind it.
type Step struct {
	Config *container.Config
	// Process boots the guest for Config's process, which Run starts; it
	// serves its root's files once the process has ended, until Close.
	// Without one, the guest serves them from the start.
	Process bool
	// Writable gives the guest a writable layer, a scratch disk of
	// Config.StorageSize made as it boots and deleted as it stops, whose
	// changes the guest serves as RootDiff. Without it, the guest's
	// writable layer is an empty one in memory, for a guest only read from.
	Writable bool
	// IO takes the process's output.
	IO BootIO
}

// BootStep boots the guest s describes, and returns once init is ready to
// serve its files or to start its process.
func BootStep(ctx context.Context, root string, s Step) (*Guest, error) {
	if s.Config.FreeBSD() {
		return bootFreeBSDStep(ctx, root, s)
	}
	layer := ReadyLayer(nil, false)
	if s.Writable {
		layer = StartLayer(ScratchPath(root), s.Config.StorageSize, true)
	}
	what := "the guest serving a build step's files"
	if s.Process {
		what = "the guest of a build step"
	}
	return bootGuest(ctx, root, s.Config, layer, s.Process, nil, s.IO, what)
}
