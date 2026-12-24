//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/quasidock/runwhp/internal/guestfiles"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// layerMountsDir is where init stacks the layers of MountLayers mounts, and
// discardDir where it keeps what rw binds write, in the initramfs.
const (
	layerMountsDir = "/layermounts"
	discardDir     = "/discard"
)

// layerSources are the paths MountLayers mounts take, in the initramfs, by
// the mount's index in the spec's Mounts; a seed's is at -1-i, for the
// volume mount i it fills.
var layerSources = map[int]string{}

// seedOf is what fills m's volume when it is new, or nil.
func seedOf(m guestspec.Mount) *guestspec.Mount {
	if m.Kind != guestspec.MountVolume || m.Init == nil {
		return nil
	}
	return m.Init.Seed
}

// prepareLayerMounts stacks the layers of each MountLayers mount, and of
// each seed of that kind, and finds whether each mount's path is a file.
// It runs once the layers are mounted, before the init layer is planned,
// which needs to know.
func prepareLayerMounts(spec *guestspec.Spec) error {
	for i := range spec.Mounts {
		m := &spec.Mounts[i]
		if m.Kind == guestspec.MountLayers {
			p, file, err := stackLayers(spec, fmt.Sprint(i), *m)
			if err != nil {
				return fmt.Errorf("mount %s: %w", m.Target, err)
			}
			layerSources[i], m.File = p, file
		}
		if s := seedOf(*m); s != nil && s.Kind == guestspec.MountLayers {
			p, file, err := stackLayers(spec, fmt.Sprintf("seed-%d", i), *s)
			if err != nil {
				return fmt.Errorf("mount %s: from=: %w", m.Target, err)
			}
			if file {
				return fmt.Errorf("mount %s: from=: %s is not a directory", m.Target, s.Path)
			}
			layerSources[-1-i] = p
		}
	}
	return nil
}

// stackLayers stacks m's layers, as an image's are, at a directory named
// name, and returns the path m mounts in them, and whether it is a file.
// Symlinks on the way are followed within the stack. One layer, read-only,
// is taken as it is mounted; none is an empty directory. With m.Discard
// the stack takes writes, in memory.
func stackLayers(spec *guestspec.Spec, name string, m guestspec.Mount) (string, bool, error) {
	total := spec.Layers + spec.ExtraLayers
	var lower []string
	for j := len(m.Layers) - 1; j >= 0; j-- {
		n := m.Layers[j]
		if n < 0 || n >= total {
			return "", false, fmt.Errorf("layer %d of %d", n, total)
		}
		lower = append(lower, layerDir(n))
	}
	dir := filepath.Join(layerMountsDir, name)
	switch {
	case len(lower) == 1 && !m.Discard:
		dir = lower[0]
	case len(lower) == 0 && !m.Discard:
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", false, err
		}
	default:
		if len(lower) == 0 {
			empty := dir + ".empty"
			if err := os.MkdirAll(empty, 0o755); err != nil {
				return "", false, err
			}
			lower = []string{empty}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", false, err
		}
		opts := "lowerdir=" + strings.Join(lower, ":")
		if m.Discard {
			upper, err := memoryUpper(dir + ".rw")
			if err != nil {
				return "", false, err
			}
			opts += upper
		}
		if err := syscall.Mount("overlay", dir, "overlay", 0, opts); err != nil {
			return "", false, fmt.Errorf("stacking layers %v: %w", m.Layers, err)
		}
	}
	p, err := guestfiles.Resolve(dir, path.Clean("/"+m.Path))
	if err != nil {
		return "", false, err
	}
	fi, err := os.Stat(p)
	if os.IsNotExist(err) {
		return "", false, fmt.Errorf("%q: not found", path.Clean("/"+m.Path))
	}
	if err != nil {
		return "", false, err
	}
	return p, !fi.IsDir(), nil
}

// memoryUpper mounts a tmpfs at dir for an overlay's writes, and returns
// the overlay's options for it.
func memoryUpper(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "mode=755"); err != nil {
		return "", fmt.Errorf("mounting a tmpfs for writes: %w", err)
	}
	for _, d := range []string{"upper", "work"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			return "", err
		}
	}
	return ",upperdir=" + dir + "/upper,workdir=" + dir + "/work", nil
}

// discardWrites returns where mount i, of src, takes writes the guest
// keeps in memory and src never sees: an overlay above src, a directory,
// or a copy of src, a file.
func discardWrites(src string, i int, file bool) (string, error) {
	dir := filepath.Join(discardDir, fmt.Sprint(i))
	if file {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "mode=755"); err != nil {
			return "", fmt.Errorf("mounting a tmpfs for writes: %w", err)
		}
		dst := filepath.Join(dir, "file")
		return dst, copyFile(src, dst)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	upper, err := memoryUpper(dir + ".rw")
	if err != nil {
		return "", err
	}
	if err := syscall.Mount("overlay", dir, "overlay", 0, "lowerdir="+src+upper); err != nil {
		return "", fmt.Errorf("an overlay for writes: %w", err)
	}
	return dir, nil
}

// copyFile copies the file src to dst, with its mode.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
