//go:build windows

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// parseVolumesFrom reads a --volumes-from, SRC[:ro|:rw], as Docker does:
// the container, and whether its mounts are all to be read-only.
func parseVolumesFrom(v string) (ref string, readOnly bool, err error) {
	ref, mode, withMode := strings.Cut(v, ":")
	if ref == "" {
		return "", false, fmt.Errorf("invalid volumes-from: %q", v)
	}
	if withMode {
		switch mode {
		case "ro":
			readOnly = true
		case "rw":
		default:
			return "", false, fmt.Errorf("invalid mode: %s", mode)
		}
	}
	return ref, readOnly, nil
}

// volumesFromSpecs gives the mounts --volumes-from takes from each source
// container, as Docker gives them: its bind mounts, volumes, named or
// anonymous, and sockets, at the same targets, read-only if the source's
// are or :ro asks; not its tmpfs mounts. A target own mounts already has
// is left to own, as Docker's -v overrides a --volumes-from's. The
// sources' disks are claimed as any volume's are when the container
// starts: a created source's VM gives the volume up, and a running one
// that has it alone is asked to restart.
func volumesFromSpecs(store *container.Store, refs []string, own []mountSpec) ([]mountSpec, error) {
	taken := map[string]bool{}
	for _, m := range own {
		taken[m.target] = true
	}
	var out []mountSpec
	for _, v := range refs {
		ref, readOnly, err := parseVolumesFrom(v)
		if err != nil {
			return nil, err
		}
		src, err := store.Resolve(ref)
		if errors.Is(err, container.ErrNotFound) {
			return nil, fmt.Errorf("No such container: %s", ref)
		}
		if err != nil {
			return nil, err
		}
		for _, m := range src.Config.Mounts {
			if taken[m.Target] {
				continue
			}
			spec, ok, err := mountFrom(src, m)
			if err != nil {
				return nil, fmt.Errorf("--volumes-from %s: %w", ref, err)
			}
			if !ok {
				continue
			}
			spec.readOnly = spec.readOnly || readOnly
			taken[m.Target] = true
			out = append(out, spec)
		}
	}
	return out, nil
}

// mountFrom is the mount spec that gives another container src's mount m;
// ok is false for one Docker does not give, a tmpfs.
func mountFrom(src *container.Container, m guestspec.Mount) (spec mountSpec, ok bool, err error) {
	cfg := src.Config
	spec = mountSpec{kind: m.Kind, target: m.Target, readOnly: m.ReadOnly, noCopy: m.NoCopy}
	switch m.Kind {
	case guestspec.MountBind:
		sh, found := shareOf(cfg, m)
		if !found {
			return spec, false, fmt.Errorf("its bind mount at %s has no share", m.Target)
		}
		spec.source, spec.readOnly, spec.delegated = sh.Path, m.ReadOnly || sh.ReadOnly, sh.Delegated
	case guestspec.MountVolume:
		if m.Volume >= len(cfg.Volumes) {
			return spec, false, fmt.Errorf("its volume at %s is not in its configuration", m.Target)
		}
		v := cfg.Volumes[m.Volume]
		if v.Exclusive || v.Root != "" {
			return spec, false, fmt.Errorf("its volume %s at %s is its own: it needs the disk to itself", v.Name, m.Target)
		}
		spec.source = v.Name
	case guestspec.MountAnon:
		return spec, false, fmt.Errorf("its anonymous volume at %s is a directory in its writable layer, as it was run with --rm, which no other container can mount: give the volume a name, or run it without --rm", m.Target)
	case guestspec.MountSocket:
		spec.source, spec.pipe = m.Source, m.Pipe
	case guestspec.MountModules, guestspec.MountCgroup:
		spec.source = m.Source
	default: // tmpfs, and a build step's layers
		return spec, false, nil
	}
	return spec, true, nil
}

// shareOf is the share bind mount m mounts: each file system, delegated or
// not, numbers its shares from 0.
func shareOf(cfg *container.Config, m guestspec.Mount) (container.Share, bool) {
	i := m.Share
	for _, sh := range cfg.Shares {
		if sh.Delegated != m.Delegated {
			continue
		}
		if i == 0 {
			return sh, true
		}
		i--
	}
	return container.Share{}, false
}

// withVolumesFrom is mounts with what --volumes-from's sources give
// before them, and the sources as Docker's inspect names them.
func withVolumesFrom(root string, refs []string, mounts []mountSpec) ([]mountSpec, []string, error) {
	if len(refs) == 0 {
		return mounts, nil, nil
	}
	from, err := volumesFromSpecs(container.Open(root), refs, mounts)
	if err != nil {
		return nil, nil, err
	}
	return append(from, mounts...), slices.Clone(refs), nil
}
