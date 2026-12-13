package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// binfmtDir is where binfmt_misc is mounted, as Linux expects it.
const binfmtDir = "/proc/sys/fs/binfmt_misc"

// copyDir holds a member's copies of the emulators.
const copyDir = "/emulators"

// registerEmulators registers the spec's emulators with binfmt_misc, from
// their layer, mounted at layerDir(e.Layer). The kernel opens each emulator
// as it is registered (flag F), so the container's root needs none. A
// handler already registered, by the guest's container or another member,
// is left as it is. An emulator the layer does not hold is skipped.
func registerEmulators(e *guestspec.Emulator) error {
	if _, err := os.Stat(filepath.Join(binfmtDir, "register")); err != nil {
		if err := syscall.Mount("binfmt_misc", binfmtDir, "binfmt_misc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
			return fmt.Errorf("mounting binfmt_misc: %w", err)
		}
	}
	reg, err := os.OpenFile(filepath.Join(binfmtDir, "register"), os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("binfmt_misc: %w", err)
	}
	defer reg.Close()
	dir := layerDir(e.Layer)
	if e.Copy {
		if err := os.MkdirAll(copyDir, 0o755); err != nil {
			return err
		}
		if err := syscall.Mount("tmpfs", copyDir, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=755"); err != nil {
			return fmt.Errorf("mounting tmpfs on %s: %w", copyDir, err)
		}
	}
	for _, h := range e.Handlers {
		path := dir + h.Interpreter
		if e.Copy {
			if _, err := os.Stat(filepath.Join(binfmtDir, h.Name)); err == nil {
				continue
			}
			copied := filepath.Join(copyDir, h.Name)
			if err := copyFile(path, copied); errors.Is(err, os.ErrNotExist) {
				debugf("emulator %s: not in the layer", h.Name)
				continue
			} else if err != nil {
				return fmt.Errorf("emulator %s: %w", h.Name, err)
			}
			path = copied
		}
		// One write registers one handler.
		_, err := reg.Write([]byte(h.Register(path)))
		switch {
		case err == nil:
		case errors.Is(err, syscall.EEXIST):
			// Registered already, by the guest's container or a member.
		case errors.Is(err, syscall.ENOENT):
			debugf("emulator %s: not in the layer", h.Name)
		default:
			return fmt.Errorf("registering emulator %s: %w", h.Name, err)
		}
	}
	return nil
}
