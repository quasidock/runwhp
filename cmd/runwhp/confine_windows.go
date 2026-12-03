//go:build windows

package main

import (
	"errors"
	"fmt"
	"slices"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// confine reads --cap-add, --cap-drop and --security-opt into s. Without
// them, a container has Docker's default capabilities, and Docker's masked
// and read-only paths.
func (s *runSpec) confine(capAdd, capDrop, securityOpt []string) error {
	var err error
	if s.capAdd, err = parseCapAdd(capAdd); err != nil {
		return err
	}
	if s.capDrop, err = guestspec.ParseCaps(capDrop); err != nil {
		return fmt.Errorf("invalid --cap-drop: %w", err)
	}
	if s.security, err = container.ParseSecurityOpts(securityOpt); err != nil {
		return err
	}
	if !s.security.SystemPathsUnconfined {
		s.maskedPaths, s.readonlyPaths = guestspec.DefaultMaskedPaths, guestspec.DefaultReadonlyPaths
	}
	return nil
}

// parseCapAdd checks --cap-add's capabilities, and returns them as Docker
// keeps them. CAP_SYS_BOOT, with which a container could end its VM under
// runwhp, is refused, and not among ALL, as --privileged has none.
func parseCapAdd(names []string) ([]string, error) {
	caps, err := guestspec.ParseCaps(names)
	if err != nil {
		return nil, fmt.Errorf("invalid --cap-add: %w", err)
	}
	if slices.Contains(caps, "CAP_SYS_BOOT") {
		return nil, errors.New("--cap-add SYS_BOOT is not supported: the container could end its VM under runwhp")
	}
	return caps, nil
}
