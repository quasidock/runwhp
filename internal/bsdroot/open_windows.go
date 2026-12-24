package bsdroot

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/storefile"
)

// ErrNone means the store does not have a root, or one of those below it.
var ErrNone = errors.New("the store does not have the image's FreeBSD root")

// maxOver is how many roots may lie over each other: each has every read
// look once more where to go. A longer chain is made one over its lowest.
const maxOver = 16

// Root is a root opened to be read, which Close lets go of. While it is open
// neither it nor what is below it can be removed.
type Root struct {
	io.ReaderAt
	ID   ID
	over []*disk.Overlay // the top one first
	low  ID              // the lowest, a disk of its own
	disk io.ReaderAt
	open []*disk.File
}

// Open opens the root id of the store at root.
func Open(root string, id ID) (_ *Root, err error) {
	paths, ok := Chain(root, id)
	if !ok {
		return nil, ErrNone
	}
	r := &Root{ID: id}
	defer func() {
		if err != nil {
			r.Close()
		}
	}()
	for _, p := range paths {
		f, err := disk.Open(p, disk.ReadOnly)
		if err != nil {
			return nil, err
		}
		r.open = append(r.open, f)
	}
	last := len(r.open) - 1
	if n, err := r.open[last].Size(); err != nil || n != Size {
		return nil, fmt.Errorf("%s is %d bytes: %w", paths[last], n, errors.Join(err, ErrNone))
	}
	r.disk = r.open[last]
	r.ReaderAt = r.disk
	for i := last - 1; i >= 0; i-- {
		below, err := disk.OverlayBase(r.open[i])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", paths[i], err)
		}
		o, err := disk.ReadOverlay(r.ReaderAt, Size, r.open[i], below)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", paths[i], err)
		}
		r.ReaderAt, r.over = o, append([]*disk.Overlay{o}, r.over...)
		if i == last-1 {
			r.low = below
		}
	}
	return r, nil
}

// Close lets go of the root.
func (r *Root) Close() {
	for _, f := range r.open {
		f.Close()
	}
}

// New makes the file of a root over r, or over none if r is nil, at path:
// what is written to the disk it returns, and then synced, is the root,
// which Keep gives its name. The caller closes the file.
func New(path string, r *Root) (f *disk.File, d disk.Backing, err error) {
	if r == nil {
		f, err := disk.Create(path, Size, disk.Exclusive)
		return f, f, err
	}
	if f, err = disk.Create(path, disk.OverlaySize(Size), disk.Exclusive); err != nil {
		return nil, nil, err
	}
	o, err := disk.NewOverlay(r, Size, f, r.ID, disk.BootTime(), true)
	if err != nil {
		f.Close()
		os.Remove(path)
		return nil, nil, err
	}
	return f, o, nil
}

// Keep gives the file at path, which New made over r, synced and closed, the
// name of the root id in the store at root. If the store has the root
// already, the file goes.
func Keep(root, path string, r *Root, id ID) error {
	if r != nil && len(r.over)+1 > maxOver {
		merged, err := r.merge(path)
		if err != nil {
			return err
		}
		path = merged
	}
	to := Path(root, id)
	if r != nil {
		to = OverPath(root, id)
	}
	defer os.Remove(path)
	if Has(root, id) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	// One whose lower root is gone is of no use.
	os.Remove(to)
	if err := storefile.RenameNew(path, to); err != nil && !Has(root, id) {
		return err
	}
	return nil
}

// merge makes one overlay over r's lowest root of the one at path and those
// of r, and removes that at path.
func (r *Root) merge(path string) (merged string, err error) {
	f, err := disk.Open(path, disk.ReadOnly)
	if err != nil {
		return "", err
	}
	defer os.Remove(path)
	defer f.Close()
	top, err := disk.ReadOverlay(r, Size, f, r.ID)
	if err != nil {
		return "", err
	}
	merged = path + ".merged"
	mf, d, err := New(merged, &Root{ReaderAt: r.disk, ID: r.low})
	if err != nil {
		return "", err
	}
	err = disk.Merge(d.(*disk.Overlay), top, append([]*disk.Overlay{top}, r.over...))
	if err == nil {
		err = d.Sync()
	}
	mf.Close()
	if err != nil {
		os.Remove(merged)
		return "", fmt.Errorf("making one root of %d: %w", len(r.over)+1, err)
	}
	return merged, nil
}

// Aside returns a new name for a file that New makes, in the store's tmp.
func Aside(root string) (string, error) {
	dir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "freebsd-*.ufs")
	if err != nil {
		return "", err
	}
	f.Close()
	return f.Name(), os.Remove(f.Name())
}
