//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestfiles"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// startRootServer serves the container's files on guestspec.RootPort, for
// runwhp cp, export, diff and commit, or logs why it cannot. It runs in init,
// chrooted in the container's root once enterRoot has run, so paths resolve
// as the container's do, its mounts included. Nothing in the container can
// reach it: the kernel has no vsock loopback.
func startRootServer(spec *guestspec.Spec, user passwd.User) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port(guestspec.RootPort)})
		if err == nil {
			err = unix.Listen(fd, 16)
		}
		if err != nil {
			unix.Close(fd)
		}
	}
	if err != nil {
		logf("runwhp cp, export, diff and commit are not available: vsock: %v", err)
		return
	}
	guestfiles.Logf, guestfiles.Debugf = logf, debugf
	s := &guestfiles.Server{Spec: spec, User: user, Root: rootAlone, Image: imageAlone, Upper: layerRoots.upper, Lowers: layerRoots.lowers}
	for _, m := range spec.Mounts {
		if m.Kind != guestspec.MountAnon || m.NoCopy {
			continue
		}
		// Only these keep their files in the writable layer.
		if p, err := resolveIn(m.Target); err == nil {
			s.Anon = append(s.Anon, strings.TrimPrefix(path.Clean(p), "/"))
		}
	}
	go func() {
		for {
			nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
				continue
			}
			if err != nil {
				logf("root server: accept: %v", err)
				return
			}
			go func() {
				conn := os.NewFile(uintptr(nfd), "vsock")
				defer conn.Close()
				if err := s.Serve(conn); err != nil {
					debugf("root server: %v", err)
				}
			}()
		}
	}()
}

// rootAlone opens the container's root file system without what is mounted
// in it, for docker export: a copy of the root's mount alone, with nothing
// mounted below it, shows the files the mounts cover.
func rootAlone() (*os.Root, func(), error) {
	fd, err := unix.OpenTree(unix.AT_FDCWD, "/", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return nil, nil, fmt.Errorf("cloning the root's mount: %w", err)
	}
	return openTree(fd)
}

// openTree opens the root of the mount fd is, and returns what closes it.
func openTree(fd int) (*os.Root, func(), error) {
	root, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		unix.Close(fd)
		return nil, nil, err
	}
	return root, func() { unix.Close(fd) }, nil
}

// imageLowerFDs are the image's layers' directories, top first, as the
// root overlay takes them below init's own layer, opened before init
// enters the root, which hides them.
var imageLowerFDs []int

// openImageLowers opens dirs, the image's layers' directories, for image.
func openImageLowers(dirs []string) {
	for _, d := range dirs {
		fd, err := unix.Open(d, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			logf("the image's layers will not be served: %v", err)
			imageLowerFDs = nil
			return
		}
		imageLowerFDs = append(imageLowerFDs, fd)
	}
}

// imageAlone opens the image's own files: its layers, stacked read-only by
// themselves in a mount of their own that is mounted nowhere, without the
// init layer, the writable layer or any mount.
func imageAlone() (*os.Root, func(), error) {
	if len(imageLowerFDs) == 0 {
		return nil, nil, errors.New("init cannot read the image's layers")
	}
	var paths []string
	for _, fd := range imageLowerFDs {
		paths = append(paths, fmt.Sprintf("/proc/self/fd/%d", fd))
	}
	if len(paths) == 1 {
		root, err := os.OpenRoot(paths[0])
		return root, func() {}, err
	}
	fd, err := stackDetached(paths)
	if err != nil {
		return nil, nil, fmt.Errorf("stacking the image's layers: %w", err)
	}
	return openTree(fd)
}

// stackDetached makes a read-only overlay of lower, top first, mounted
// nowhere, and returns its descriptor.
func stackDetached(lower []string) (int, error) {
	fsfd, err := unix.Fsopen("overlay", unix.FSOPEN_CLOEXEC)
	if err != nil {
		return -1, err
	}
	defer unix.Close(fsfd)
	if err := unix.FsconfigSetString(fsfd, "lowerdir", strings.Join(lower, ":")); err != nil {
		return -1, err
	}
	if err := unix.FsconfigCreate(fsfd); err != nil {
		return -1, err
	}
	return unix.Fsmount(fsfd, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_RDONLY)
}
