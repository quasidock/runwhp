//go:build linux || freebsd

package guestfiles

import (
	"archive/tar"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// A container whose kernel has no overlay file system has all its files in
// one tree, that of its image with what it changed. What it changed is found
// by comparing the two.

// comparison compares a tree, now, with the one it was, a copy of it from
// before, whose files kept their numbers.
type comparison struct {
	now, was *os.Root
	// same reports whether a file has not been touched since: it is asked
	// of two of one type at one path, but not of directories.
	same func(now, was *syscall.Stat_t) bool
	// skip are the paths that are no changes, and exclude those below which
	// none is looked for, anonymous volumes.
	skip, exclude []string
}

// changes lists what now changes in was, as changes does what a writable
// layer does.
func (c *comparison) changes() ([]guestspec.Change, error) {
	kinds := map[string]int{}
	if err := c.walk(".", true, kinds); err != nil {
		return nil, err
	}
	return sortedChanges(kinds), nil
}

// sortedChanges are the changes at the paths of kinds, sorted, with every
// directory above one, which has changed too.
func sortedChanges(kinds map[string]int) []guestspec.Change {
	for p := range kinds {
		for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
			if _, ok := kinds[dir]; ok {
				break
			}
			kinds[dir] = guestspec.ChangeModify
		}
	}
	out := make([]guestspec.Change, 0, len(kinds))
	for p, kind := range kinds {
		out = append(out, guestspec.Change{Path: "/" + p, Kind: kind})
	}
	slices.SortFunc(out, func(a, b guestspec.Change) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func readNames(r *os.Root, dir string) ([]string, error) {
	f, err := r.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	slices.Sort(names)
	return names, err
}

// walk compares the directory dir of the two trees, or takes all below it
// for new if it was not one.
func (c *comparison) walk(dir string, wasDir bool, kinds map[string]int) error {
	names, err := readNames(c.now, dir)
	if err != nil {
		if dir != "." && errors.Is(err, fs.ErrNotExist) {
			return nil // removed as it is read
		}
		return err
	}
	var old []string
	if wasDir {
		if old, err = readNames(c.was, dir); err != nil {
			return err
		}
	}
	for _, name := range old {
		if _, ok := slices.BinarySearch(names, name); !ok {
			if rel := path.Join(dir, name); !slices.Contains(c.skip, rel) {
				kinds[rel] = guestspec.ChangeDelete
			}
		}
	}
	for _, name := range names {
		rel := path.Join(dir, name)
		if slices.Contains(c.skip, rel) {
			continue
		}
		fi, err := c.now.Lstat(rel)
		if err != nil {
			continue // removed as it is read
		}
		var ofi fs.FileInfo
		if _, ok := slices.BinarySearch(old, name); ok {
			if ofi, err = c.was.Lstat(rel); err != nil {
				return err
			}
		}
		st, _ := fi.Sys().(*syscall.Stat_t)
		switch {
		case ofi == nil:
			kinds[rel] = guestspec.ChangeAdd
		case fi.Mode().Type() != ofi.Mode().Type():
			kinds[rel] = guestspec.ChangeModify
		case fi.IsDir():
			if metadataDiffers(fi, ofi) {
				kinds[rel] = guestspec.ChangeModify
			}
		case !c.same(st, ofi.Sys().(*syscall.Stat_t)):
			kinds[rel] = guestspec.ChangeModify
		}
		if fi.IsDir() && !slices.Contains(c.exclude, rel) {
			if err := c.walk(rel, ofi != nil && ofi.IsDir(), kinds); err != nil {
				return err
			}
		}
	}
	return nil
}

// tar writes the changes as a layer's tar: what is new or changed, with the
// directories above it, and a whiteout for what is gone.
func (c *comparison) tar(w io.Writer, changes []guestspec.Change) error {
	t := &tarWriter{tw: tar.NewWriter(w), root: c.now, seenInodes: map[uint64]string{}, seen: map[string]bool{}, xattrs: allXattrs}
	for _, ch := range changes {
		rel := strings.TrimPrefix(ch.Path, "/")
		if ch.Kind == guestspec.ChangeDelete {
			dir, base := path.Split(rel)
			if err := t.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: dir + whiteoutPrefix + base, Mode: 0o600, Format: tar.FormatPAX}); err != nil {
				return err
			}
			continue
		}
		fi, err := t.root.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since
		}
		if err != nil {
			return err
		}
		if err := t.visit(".", rel, fi); err != nil {
			return err
		}
	}
	return t.tw.Close()
}

// metadataDiffers compares two directories as Docker's diff does: by
// their mode and owner, not their size or times.
func metadataDiffers(a, b fs.FileInfo) bool {
	sa, sb := a.Sys().(*syscall.Stat_t), b.Sys().(*syscall.Stat_t)
	return a.Mode() != b.Mode() || sa.Uid != sb.Uid || sa.Gid != sb.Gid
}
