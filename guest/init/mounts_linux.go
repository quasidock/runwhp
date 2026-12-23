//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// sharesDir is where init mounts the host's shares, and delegatedDir the
// delegated ones, in the initramfs. Once enterRoot has moved the
// container's root over them, nothing can reach them.
const (
	sharesDir    = "/shares"
	delegatedDir = "/shares-delegated"
)

// mountAll makes the container's mounts: binds of the host's shares, named
// and anonymous volumes, tmpfs mounts, and sockets reaching the host's
// pipes. Host files without an owner of their own belong to the spec's
// BindOwner, or the container's user.
//
// Volumes are filled from the image first, before anything is mounted over
// it, so a volume under a bind mount gets what the image has there, not
// what the host has. Then every mount is made in the spec's order, parents
// first.
func mountAll(spec *guestspec.Spec, user passwd.User) error {
	binds, delegated := false, false
	for _, m := range spec.Mounts {
		binds = binds || m.Kind == guestspec.MountBind && !m.Delegated
		delegated = delegated || m.Kind == guestspec.MountBind && m.Delegated
		if s := seedOf(m); s != nil && s.Kind == guestspec.MountBind {
			binds = true
		}
	}
	owner := user
	if binds || delegated {
		var err error
		if owner, err = bindOwner(spec, user); err != nil {
			return err
		}
	}
	if binds {
		fd, err := mountShares(fsTag(guestspec.FSTag), sharesDir, owner)
		if err != nil {
			return err
		}
		storage.shares = fd
	}
	if delegated {
		fd, err := mountShares(fsTag(guestspec.FSTagDelegated), delegatedDir, owner)
		if err != nil {
			return err
		}
		storage.delegated = fd
	}
	if err := prepareVolumes(spec); err != nil {
		return err
	}
	for i, m := range spec.Mounts {
		if m.Kind == guestspec.MountSocket && spec.Serve != "" {
			// A stopped container's files have no host side to reach.
			continue
		}
		target, err := resolveIn(m.Target)
		if err != nil {
			return fmt.Errorf("mount point %s: %w", m.Target, err)
		}
		if err := makeMountPoint(target, m.File); err != nil {
			return fmt.Errorf("mount point %s: %w", m.Target, err)
		}
		var source, what string
		switch m.Kind {
		case guestspec.MountBind:
			source, what = shareSource(m), fmt.Sprintf("share %d", m.Share)
			if m.Delegated {
				what = fmt.Sprintf("delegated share %d", m.Share)
			}
			if m.Discard {
				if source, err = discardWrites(source, i, m.File); err != nil {
					return fmt.Errorf("mount %s: %w", m.Target, err)
				}
				m.ReadOnly = false
			}
		case guestspec.MountLayers:
			source, what = layerSources[i], "layers "+fmt.Sprint(m.Layers)
			m.ReadOnly = m.ReadOnly && !m.Discard
		case guestspec.MountVolume:
			source, what = filepath.Join(volumeDir(m.Volume), guestspec.VolumeData), "volume "+m.Name
		case guestspec.MountAnon:
			source, what = anonDir(i), "an anonymous volume"
		case guestspec.MountCgroup:
			// Bound once init has made the container's cgroup: see
			// bindCgroup.
			continue
		case guestspec.MountModules:
			if err := mountModules(target, m.Path); err != nil {
				return fmt.Errorf("mounting the kernel's modules on %s: %w", m.Target, err)
			}
			debugf("mounted the kernel's modules, %s, on %s", m.Path, m.Target)
			continue
		case guestspec.MountTmpfs:
			flags, data := tmpfsFlags(m.Options)
			if err := syscall.Mount("tmpfs", target, "tmpfs", flags, data); err != nil {
				return fmt.Errorf("mounting a tmpfs on %s: %w", m.Target, err)
			}
			debugf("mounted a tmpfs on %s (%s)", m.Target, m.Options)
			continue
		case guestspec.MountSocket:
			p, err := listenSocket(spec, i)
			if err != nil {
				return fmt.Errorf("socket %s: %w", m.Target, err)
			}
			source, what = p, "a socket for "+m.Pipe
			m.ReadOnly = false // a socket is connected to, not written
		default:
			return fmt.Errorf("mount %s: unknown kind %q", m.Target, m.Kind)
		}
		if err := syscall.Mount(source, target, "", syscall.MS_BIND, ""); err != nil {
			return fmt.Errorf("mounting %s on %s: %w", what, m.Target, err)
		}
		if m.ReadOnly {
			if err := syscall.Mount("", target, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, ""); err != nil {
				return fmt.Errorf("making %s read-only: %w", m.Target, err)
			}
		}
		debugf("mounted %s on %s (read-only %v)", what, m.Target, m.ReadOnly)
	}
	return nil
}

// mountModules mounts at target what the guest kernel has of p,
// /lib/modules or below it: the guest has no module files, so a read-only
// tmpfs, with the kernel's release in it for /lib/modules itself, as
// kubeadm and kube-proxy look for it.
func mountModules(target, p string) error {
	if err := syscall.Mount("tmpfs", target, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "mode=755,size=64k"); err != nil {
		return err
	}
	if p == "/lib/modules" {
		var u unix.Utsname
		if err := unix.Uname(&u); err != nil {
			return err
		}
		if err := os.Mkdir(filepath.Join(target, unix.ByteSliceToString(u.Release[:])), 0o755); err != nil {
			return err
		}
	}
	return syscall.Mount("", target, "", syscall.MS_REMOUNT|syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "mode=755,size=64k")
}

// bindDockerInit binds init's own binary, the initramfs's /init, read-only
// at /sbin/docker-init for --init, as Docker binds its docker-init.
func bindDockerInit(spec *guestspec.Spec) error {
	if !spec.Init {
		return nil
	}
	target, err := resolveIn(dockerInitPath)
	if err == nil {
		err = makeMountPoint(target, true)
	}
	if err == nil {
		err = syscall.Mount("/init", target, "", syscall.MS_BIND, "")
	}
	if err == nil {
		err = syscall.Mount("", target, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, "")
	}
	if err != nil {
		return fmt.Errorf("binding %s for --init: %w", dockerInitPath, err)
	}
	return nil
}

// bindOwner is the user host files without an owner of their own belong to:
// the spec's BindOwner, or user, the container's.
func bindOwner(spec *guestspec.Spec, user passwd.User) (passwd.User, error) {
	if spec.BindOwner == "" {
		return user, nil
	}
	owner, err := guestproc.LookupUser(root, spec.BindOwner)
	if err != nil && spec.BindOwnerOptional {
		logf("the host's files belong to the container's user: %v", err)
		return user, nil
	}
	if err != nil {
		return user, fail(guestspec.ExitRuntime, "the owner of the host's files: %v", err)
	}
	return owner, nil
}

// mountShares mounts the virtio-fs device tagged tag at dir and makes owner
// the owner of host files without one of their own. It returns a descriptor
// on the mount, for stopStorage to sync, or -1.
func mountShares(tag, dir string, owner passwd.User) (int, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return -1, err
	}
	if err := mountVirtiofs(tag, dir); err != nil {
		return -1, fmt.Errorf("mounting the host's files (%s): %w", tag, err)
	}
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		fd = -1
	}
	ids := fmt.Sprintf("%d:%d", owner.UID, owner.GID)
	if err := syscall.Setxattr(dir, guestspec.OwnerXattr, []byte(ids), 0); err != nil {
		return fd, fmt.Errorf("setting the owner of the host's files (%s): %w", tag, err)
	}
	return fd, nil
}

// mountVirtiofs mounts the virtio-fs device tagged tag at dir. A built-in
// driver has probed every device before init runs, but one loaded as a
// module, as WSL's kernel has it, probes them as the kernel gets to it:
// a tag not there yet is given a moment.
func mountVirtiofs(tag, dir string) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Mount(tag, dir, "virtiofs", 0, "")
		if err == nil || !errors.Is(err, syscall.ENOENT) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

// shareSource is where a bind mount's share is, under the mount of its
// device.
func shareSource(m guestspec.Mount) string {
	dir := sharesDir
	if m.Delegated {
		dir = delegatedDir
	}
	return filepath.Join(dir, strconv.Itoa(m.Share))
}

// tmpfsFlags splits a tmpfs's options into mount flags and the options
// tmpfs itself reads.
func tmpfsFlags(options string) (uintptr, string) {
	var flags uintptr
	var data []string
	for _, o := range strings.Split(options, ",") {
		switch o {
		case "":
		case "noexec":
			flags |= syscall.MS_NOEXEC
		case "nosuid":
			flags |= syscall.MS_NOSUID
		case "nodev":
			flags |= syscall.MS_NODEV
		case "ro":
			flags |= syscall.MS_RDONLY
		default:
			data = append(data, o)
		}
	}
	return flags, strings.Join(data, ",")
}

// makeMountPoint creates a missing mount point: a directory, or an empty
// file for a file.
func makeMountPoint(p string, file bool) error {
	fi, err := os.Stat(p)
	switch {
	case err == nil && fi.IsDir() == file:
		if file {
			return errors.New("is a directory, and a file is mounted there")
		}
		return errors.New("is not a directory, and a directory is mounted there")
	case err == nil:
		return nil
	case !os.IsNotExist(err):
		return err
	}
	if !file {
		return os.MkdirAll(p, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// resolveIn returns where the container path p lies below root, following
// symlinks the way the container would see them: an absolute link starts
// from the container's root, and ".." never climbs above it. The first
// missing component ends the walk; the rest is kept as given.
func resolveIn(p string) (string, error) { return resolveUnder(root, p) }

// resolveUnder is resolveIn for the files under base, as their root.
func resolveUnder(base, p string) (string, error) {
	resolved := "/"
	parts := strings.Split(p, "/")
	for links := 0; len(parts) > 0; {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			resolved = path.Dir(resolved)
			continue
		}
		next := path.Join(resolved, part)
		fi, err := os.Lstat(filepath.Join(base, next))
		if os.IsNotExist(err) {
			resolved = path.Join(append([]string{next}, parts...)...)
			break
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > 40 {
			return "", syscall.ELOOP
		}
		target, err := os.Readlink(filepath.Join(base, next))
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			resolved = "/"
		}
		parts = append(strings.Split(target, "/"), parts...)
	}
	return filepath.Join(base, resolved), nil
}
