package vmm

import (
	"testing"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/emulator"
)

// A container of another platform gets the emulators as its last extra
// layer, with every handler; one of the host's gets none.
func TestContainerSpecEmulator(t *testing.T) {
	logf := func(string, ...any) {}
	cfg := &container.Config{Args: []string{"true"}}
	spec := containerSpec(cfg, &containerStorage{layerCount: 3}, true, false, nil, bootHooks{}, guestOpts{}, 0, logf)
	if spec.Emulator != nil || spec.ExtraLayers != 0 {
		t.Errorf("an amd64 container's spec has emulators: %+v", spec.Emulator)
	}
	spec = containerSpec(cfg, &containerStorage{layerCount: 3, extraLayers: 2, emulator: true}, true, false, nil, bootHooks{}, guestOpts{}, 0, logf)
	if e := spec.Emulator; e == nil || e.Layer != 4 || e.Copy || len(e.Handlers) != len(emulator.Handlers) || spec.ExtraLayers != 2 {
		t.Errorf("spec's emulators: %+v", spec.Emulator)
	}
}
