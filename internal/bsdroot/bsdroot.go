// Package bsdroot names and sweeps the roots of FreeBSD images: for each
// image a FreeBSD container was made of, a UFS file system that holds its
// layers, one over the other, which its containers' writable layers go over
// and no guest writes to.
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
)

const (
	// Size is the size of a root's file system, of which the host's disk
	// takes what is written.
	Size = 64 << 30
	// format goes into a root's name: raised when what init makes of the
	// same layers changes.
	format = 5

	suffix = ".ufs"
)

func dir(root string) string { return filepath.Join(root, "freebsd") }

// Path is where the store at root keeps the root of the image with layers
// diffIDs, bottom first, and its name.
func Path(root string, diffIDs []string) (path string, id [32]byte) {
	id = sha256.Sum256(fmt.Appendf(nil, "%d %d %s", format, int64(Size), strings.Join(diffIDs, " ")))
	return filepath.Join(dir(root), hex.EncodeToString(id[:])+suffix), id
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
		if strings.HasSuffix(e.Name(), suffix) {
			out = append(out, filepath.Join(dir(root), e.Name()))
		}
	}
	return out, nil
}
