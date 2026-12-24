//go:build linux || freebsd

package guestfiles

import (
	"archive/tar"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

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
	same func(now, was *unix.Stat_t) bool
	// skip are the paths that are no changes, exclude those below which
	// none is looked for, anonymous volumes, and hidden those that are none
	// if they are new and hold nothing else that is.
	skip, exclude, hidden []string
}

// changes lists what now changes in was, as changes does what a writable
// layer does.
func (c *comparison) changes() ([]guestspec.Change, error) {
	kinds, err := c.walk()
	if err != nil {
		return nil, err
	}
	// The deepest first.
	hidden := slices.Clone(c.hidden)
	slices.SortFunc(hidden, func(a, b string) int { return strings.Compare(b, a) })
	for _, rel := range hidden {
		if kind, ok := kinds[rel]; !ok || kind != guestspec.ChangeAdd {
			continue
		}
		holds := false
		for p := range kinds {
			holds = holds || strings.HasPrefix(p, rel+"/")
		}
		if !holds {
			delete(kinds, rel)
		}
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

// A treeWalk compares the trees a directory at a time, several at once. A
// directory is reached from the one above it, without following a link: an
// os.Root would open all of a path's anew for each file.
type treeWalk struct {
	c     *comparison
	tasks sync.WaitGroup
	free  chan struct{} // as many as may walk beside the first
	mu    sync.Mutex    // guards the rest
	kinds map[string]int
	err   error
}

func (c *comparison) walk() (map[string]int, error) {
	now, err := c.now.Open(".")
	if err != nil {
		return nil, err
	}
	was, err := c.was.Open(".")
	if err != nil {
		now.Close()
		return nil, err
	}
	w := &treeWalk{c: c, free: make(chan struct{}, runtime.NumCPU()-1), kinds: map[string]int{}}
	w.dir(".", now, was)
	w.tasks.Wait()
	return w.kinds, w.err
}

func (w *treeWalk) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil {
		w.err = err
	}
}

func sortedNames(f *os.File) ([]string, error) {
	names, err := f.Readdirnames(-1)
	slices.Sort(names)
	return names, err
}

func statAt(dir *os.File, name string) (*unix.Stat_t, error) {
	var st unix.Stat_t
	err := ignoringEINTR(func() error { return unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) })
	return &st, err
}

func openDirAt(dir *os.File, name string) (*os.File, error) {
	fd := -1
	err := ignoringEINTR(func() (err error) {
		fd, err = unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func ignoringEINTR(f func() error) error {
	for {
		if err := f(); err != unix.EINTR {
			return err
		}
	}
}

// dir compares the directory rel of the two trees, or takes all below it for
// new if was, which it was not then, is nil. It closes both.
func (w *treeWalk) dir(rel string, now, was *os.File) {
	defer now.Close()
	kinds := map[string]int{}
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		maps.Copy(w.kinds, kinds)
	}()
	names, err := sortedNames(now)
	var old []string
	if was != nil {
		defer was.Close()
		var werr error
		old, werr = sortedNames(was)
		err = cmp.Or(err, werr)
	}
	if err != nil {
		w.fail(fmt.Errorf("/%s: %w", rel, err))
		return
	}
	skipped := func(p string) bool { return slices.Contains(w.c.skip, p) }
	for _, name := range old {
		if _, ok := slices.BinarySearch(names, name); !ok {
			if p := path.Join(rel, name); !skipped(p) {
				kinds[p] = guestspec.ChangeDelete
			}
		}
	}
	for _, name := range names {
		p := path.Join(rel, name)
		if skipped(p) {
			continue
		}
		st, err := statAt(now, name)
		if err != nil {
			continue // removed as it is read
		}
		var ost *unix.Stat_t
		if _, ok := slices.BinarySearch(old, name); ok {
			if ost, err = statAt(was, name); err != nil {
				w.fail(fmt.Errorf("the image's /%s: %w", p, err))
				return
			}
		}
		isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
		wasDir := ost != nil && ost.Mode&unix.S_IFMT == unix.S_IFDIR
		switch {
		case ost == nil:
			kinds[p] = guestspec.ChangeAdd
		case isDir && wasDir:
			// Its times and size say that names in it came or went.
			if st.Mode != ost.Mode || st.Uid != ost.Uid || st.Gid != ost.Gid {
				kinds[p] = guestspec.ChangeModify
			}
		case st.Mode&unix.S_IFMT != ost.Mode&unix.S_IFMT || !w.c.same(st, ost):
			kinds[p] = guestspec.ChangeModify
		}
		if !isDir || slices.Contains(w.c.exclude, p) {
			continue
		}
		below, err := openDirAt(now, name)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && err != unix.ENOTDIR && err != unix.ELOOP {
				w.fail(fmt.Errorf("/%s: %w", p, err))
				return
			}
			continue // removed, or replaced, as it is read
		}
		var wasBelow *os.File
		if wasDir {
			if wasBelow, err = openDirAt(was, name); err != nil {
				below.Close()
				w.fail(fmt.Errorf("the image's /%s: %w", p, err))
				return
			}
		}
		select {
		case w.free <- struct{}{}:
			w.tasks.Add(1)
			go func() {
				defer func() { <-w.free; w.tasks.Done() }()
				w.dir(p, below, wasBelow)
			}()
		default:
			w.dir(p, below, wasBelow)
		}
	}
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
