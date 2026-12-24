// Package bsdroot names, opens and sweeps the roots of FreeBSD images: for
// each image a FreeBSD container was made of, a UFS file system that holds
// its layers, one over the other, which its containers' writable layers go
// over and no guest writes to.
//
// A root is a disk of its own, or an overlay over the root of the lowest of
// its image's layers, which has what the others change: an image built
// from another shares its root so, and each step of a build leaves the root
// the next one starts from.
package bsdroot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/storefile"
)

const (
	// Size is the size of a root's file system, of which the host's disk
	// takes what is written.
	Size = 64 << 30
	// format goes into a root's name: raised when what init makes of the
	// same layers changes. Containers kept since an older one lie over the
	// root they were made with, which their layers name.
	format = 6

	suffix = ".ufs"
	// overSuffix is that of a root over another, a disk.Overlay whose
	// header names it.
	overSuffix = ".ufo"
)

// ID names a root.
type ID = [32]byte

func dir(root string) string { return filepath.Join(root, "freebsd") }

// Name is the name of the root of the image with layers diffIDs, bottom
// first.
func Name(diffIDs []string) ID {
	return sha256.Sum256(fmt.Appendf(nil, "%d %d %s", format, int64(Size), strings.Join(diffIDs, " ")))
}

// Path is where the store at root keeps the root id if it is a disk of its
// own, and OverPath if it lies over another.
func Path(root string, id ID) string     { return at(root, id, suffix) }
func OverPath(root string, id ID) string { return at(root, id, overSuffix) }

func at(root string, id ID, suffix string) string {
	return filepath.Join(dir(root), hex.EncodeToString(id[:])+suffix)
}

// Chain returns the paths of the root id and of those below it, the last a
// disk of its own, or false if the store has not all of them.
func Chain(root string, id ID) ([]string, bool) {
	var paths []string
	for len(paths) < 256 { // more than any chain is long
		p := Path(root, id)
		if _, err := os.Stat(p); err == nil {
			return append(paths, p), true
		}
		p = OverPath(root, id)
		below, err := Below(p)
		if err != nil {
			return nil, false
		}
		paths, id = append(paths, p), below
	}
	return nil, false
}

// Has reports whether the store has the root id, whole.
func Has(root string, id ID) bool {
	_, ok := Chain(root, id)
	return ok
}

// Below is the name of the root that the overlay at path lies over: a root
// itself, or a container's writable layer.
func Below(path string) (ID, error) {
	f, err := storefile.Open(path)
	if err != nil {
		return ID{}, err
	}
	defer f.Close()
	return disk.OverlayBase(f)
}

// List lists the paths of the roots in the store.
func List(root string) ([]string, error) {
	entries, err := os.ReadDir(dir(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), suffix) || strings.HasSuffix(e.Name(), overSuffix) {
			out = append(out, filepath.Join(dir(root), e.Name()))
		}
	}
	return out, nil
}
