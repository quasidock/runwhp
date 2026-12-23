package main

import (
	"archive/tar"
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// makeBase makes an image's root on the root disk: its layers' tars, each
// on a disk, unpacked one over the other.
func makeBase(spec *guestspec.Spec, devs map[string]string) error {
	dev := devs[guestspec.RootSerial]
	if dev == "" {
		return errors.New("there is no root disk")
	}
	// Written as it comes: the disk is synced as it is unmounted, and one
	// left half made is thrown away.
	if err := mountAt("ufs", dev, root, mntAsync|mntNoAtime); err != nil {
		return err
	}
	for i := range spec.Layers {
		dev := devs[guestspec.LayerSerial(i)]
		if dev == "" {
			return fmt.Errorf("layer %d has no disk", i)
		}
		f, err := os.Open(dev)
		if err != nil {
			return err
		}
		n, err := unpackLayer(bufio.NewReaderSize(f, 1<<20), root)
		f.Close()
		if err != nil {
			return fmt.Errorf("unpacking layer %d: %w", i, err)
		}
		debugf("layer %d: %d entries", i, n)
	}
	// Room for what init makes in every container.
	for _, dir := range []string{"/dev", "/etc"} {
		if _, err := makeDir(dir); err != nil {
			return err
		}
	}
	return nil
}

const (
	whiteoutPrefix = ".wh."
	opaqueName     = ".wh..wh..opq"
)

// unpackLayer unpacks an OCI layer's tar over dir, whose lower layers are
// there, and returns how many entries it had. Names are taken below dir,
// through the links the layers make in it.
func unpackLayer(r io.Reader, dir string) (int, error) {
	type dirTime struct {
		path         string
		atime, mtime time.Time
	}
	var dirs []dirTime
	made := map[string]bool{} // what this layer has, which an opaque directory keeps
	tr := tar.NewReader(r)
	count := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
		count++
		name := path.Clean("/" + h.Name)
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		parent, base := path.Split(name)
		at, err := guestproc.Resolve(dir, parent)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !isDir(at) {
			at, err = makeParents(dir, parent)
		}
		if err != nil {
			return count, fmt.Errorf("%s: %w", name, err)
		}
		if base == opaqueName {
			if err := clearDir(at, made); err != nil {
				return count, fmt.Errorf("%s: %w", name, err)
			}
			continue
		}
		if gone, ok := strings.CutPrefix(base, whiteoutPrefix); ok {
			if gone == "" || gone == "." || gone == ".." {
				return count, fmt.Errorf("%s is no whiteout", name)
			}
			if err := os.RemoveAll(filepath.Join(at, gone)); err != nil {
				return count, err
			}
			continue
		}
		p := at
		if name != "/" {
			p = filepath.Join(at, base)
		}
		if err := unpackEntry(h, tr, dir, p); err != nil {
			return count, fmt.Errorf("%s: %w", name, err)
		}
		for q := p; len(q) > len(dir) && !made[q]; q = filepath.Dir(q) {
			made[q] = true
		}
		if h.Typeflag == tar.TypeDir {
			dirs = append(dirs, dirTime{p, h.AccessTime, h.ModTime})
		}
	}
	// Last, as what went into them changed them.
	for _, d := range dirs {
		setTimes(d.path, d.atime, d.mtime)
	}
	// What follows the tar on the disk is padding.
	return count, nil
}

func isDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

// makeParents makes directories a layer's tar leaves out.
func makeParents(dir, p string) (string, error) {
	at, host := "/", dir
	for _, name := range strings.Split(strings.Trim(p, "/"), "/") {
		at = path.Join(at, name)
		var err error
		if host, err = guestproc.Resolve(dir, at); err != nil {
			return "", err
		}
		if fi, err := os.Lstat(host); err == nil && !fi.IsDir() {
			if err := os.Remove(host); err != nil {
				return "", err
			}
		}
		if err := os.Mkdir(host, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return host, nil
}

// clearDir removes what lower layers have in and below a directory this
// layer makes opaque, but not what the layer itself has put there.
func clearDir(dir string, made map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		switch {
		case !made[p]:
			err = os.RemoveAll(p)
		case e.IsDir():
			err = clearDir(p, made)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func unpackEntry(h *tar.Header, r io.Reader, dir, p string) error {
	fi, err := os.Lstat(p)
	exists := err == nil
	if exists && !(fi.IsDir() && h.Typeflag == tar.TypeDir) {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	perm := uint32(h.Mode & 0o7777)
	switch h.Typeflag {
	case tar.TypeDir:
		if !exists || !fi.IsDir() {
			if err := unix.Mkdir(p, 0o700); err != nil {
				return err
			}
		}
	case tar.TypeReg:
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	case tar.TypeSymlink:
		if err := os.Symlink(h.Linkname, p); err != nil {
			return err
		}
	case tar.TypeLink:
		target := path.Clean("/" + h.Linkname)
		at, err := guestproc.Resolve(dir, path.Dir(target))
		if err != nil {
			return err
		}
		// The name itself, not what it points to: a link to a symlink.
		return unix.Linkat(unix.AT_FDCWD, filepath.Join(at, path.Base(target)), unix.AT_FDCWD, p, 0)
	case tar.TypeFifo:
		if err := unix.Mkfifo(p, 0o600); err != nil {
			return err
		}
	case tar.TypeChar, tar.TypeBlock:
		// Nodes mean nothing outside devfs on FreeBSD.
		return nil
	default:
		return fmt.Errorf("an entry of type %q", h.Typeflag)
	}
	if err := unix.Lchown(p, h.Uid, h.Gid); err != nil {
		return err
	}
	if h.Typeflag != tar.TypeSymlink {
		if err := unix.Chmod(p, perm); err != nil { // after chown, which clears setuid
			return err
		}
	}
	for k, v := range h.PAXRecords {
		attr, ok := strings.CutPrefix(k, "SCHILY.xattr.user.")
		if !ok || v == "" {
			continue
		}
		b := []byte(v)
		if _, err := unix.ExtattrSetLink(p, unix.EXTATTR_NAMESPACE_USER, attr, uintptr(unsafe.Pointer(&b[0])), len(b)); err != nil {
			return fmt.Errorf("extended attribute %s: %w", attr, err)
		}
	}
	if h.Typeflag != tar.TypeDir {
		setTimes(p, h.AccessTime, h.ModTime)
	}
	return nil
}

func setTimes(p string, atime, mtime time.Time) {
	if atime.IsZero() {
		atime = mtime
	}
	ts := []unix.Timespec{unix.NsecToTimespec(atime.UnixNano()), unix.NsecToTimespec(mtime.UnixNano())}
	unix.UtimesNanoAt(unix.AT_FDCWD, p, ts, unix.AT_SYMLINK_NOFOLLOW)
}

// fillVolume gives an empty volume, mounted at to, what the container has at
// from, as Docker fills one: from's owner and mode too.
func fillVolume(from, to string) error {
	entries, err := os.ReadDir(to)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != ".snap" && e.Name() != "lost+found" {
			return nil // it has files
		}
	}
	links := map[uint64]string{}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		return copyEntry(p, filepath.Join(to, rel), links)
	})
}

// copyEntry copies one file, directory without its entries, or link, with
// its owner, mode and times. links are the files of several names copied so
// far.
func copyEntry(from, to string, links map[uint64]string) error {
	var st unix.Stat_t
	if err := unix.Lstat(from, &st); err != nil {
		return err
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		if err := os.Mkdir(to, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	case syscall.S_IFREG:
		if st.Nlink > 1 {
			if first := links[st.Ino]; first != "" {
				return os.Link(first, to)
			}
			links[st.Ino] = to
		}
		if err := copyFile(from, to); err != nil {
			return err
		}
	case syscall.S_IFLNK:
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, to); err != nil {
			return err
		}
	case syscall.S_IFIFO:
		if err := unix.Mkfifo(to, 0o600); err != nil {
			return err
		}
	default:
		return nil // sockets and devices are left out
	}
	if err := unix.Lchown(to, int(st.Uid), int(st.Gid)); err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
		if err := unix.Chmod(to, uint32(st.Mode&0o7777)); err != nil {
			return err
		}
	}
	setTimes(to, time.Unix(st.Atim.Unix()), time.Unix(st.Mtim.Unix()))
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
