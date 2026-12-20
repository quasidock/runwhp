//go:build windows

package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/quasidock/runwhp/internal/dockerfmt"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/layer"
)

// hold takes the store's lock shared, for a command that adds records.
func hold() (string, func(), bool) {
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return "", nil, false
	}
	release, err := gc.Hold(root)
	if err != nil {
		errorf("%v", err)
		return "", nil, false
	}
	return root, release, true
}

// findImage finds the image arg names, by reference or ID, among complete
// records: one whose layers are all in the store.
func findImage(is *image.Store, arg string) (*image.Record, error) {
	found, err := is.Find(arg)
	if errors.Is(err, image.ErrNoSuchImage) {
		return nil, fmt.Errorf("no such image: %s", arg)
	} else if err != nil {
		return nil, err
	}
	for _, rec := range found {
		if rec.Complete {
			return rec, nil
		}
	}
	return nil, fmt.Errorf("image %s has lost layers: pull it again", arg)
}

// cmdTag runs runwhp tag SOURCE TARGET: it records the image SOURCE names
// under TARGET too, as Docker tags it, replacing whatever TARGET named. The
// new record has no registry digest: it was not pulled by that name.
func cmdTag(args []string) int {
	fs := imageFlags("tag")
	if parseFlags(fs, args) != nil || fs.NArg() != 2 {
		return 2
	}
	src, dst := fs.Arg(0), fs.Arg(1)
	target, err := name.ParseReference(dst)
	if err != nil {
		errorf("tag: %q is not a valid repository/tag: %v", dst, err)
		return 1
	}
	if _, ok := target.(name.Tag); !ok {
		errorf("tag: refusing to create a tag with a digest reference")
		return 1
	}
	root, release, ok := hold()
	if !ok {
		return 1
	}
	defer release()
	is := image.Open(root)
	rec, err := findImage(is, src)
	if err != nil {
		errorf("tag: %v", err)
		return 1
	}
	if rec.Ref == target.Name() {
		return 0
	}
	img := *rec.Image
	img.Ref, img.Digest = target.Name(), ""
	if err := is.Put(dst, &img); err != nil {
		errorf("tag: %v", err)
		return 1
	}
	return 0
}

const historyUsage = `Usage: runwhp history [-H=false] [--no-trunc] [-q] [--format table|json] IMAGE

Show how an image was built, newest step first, from its configuration.
SIZE is what each step's layer holds: the size of its files, as Docker
gives it, or for a layer pulled before runwhp kept its tar's metadata, its
ext4 image's.

  -H, --human     sizes and times for people (default true); -H=false
                  gives bytes and RFC 3339 times
  --no-trunc      do not cut CREATED BY short, and give full IDs
  -q, --quiet     print only the IDs: the image's, then <missing>
  --format FMT    table, json (an object a line) or a Go template, as
                  Docker's
`

// historyRow is one step of an image's history.
type historyRow struct {
	ID        string
	Created   time.Time
	CreatedBy string
	Size      int64
	Comment   string
}

func cmdHistory(args []string, stdout io.Writer) int {
	fs := newFlags("history", historyUsage)
	var human, noTrunc, quiet bool
	var format string
	fs.BoolVar(&human, "H", true, "")
	fs.BoolVar(&human, "human", true, "")
	fs.BoolVar(&noTrunc, "no-trunc", false, "")
	fs.BoolVar(&quiet, "q", false, "")
	fs.BoolVar(&quiet, "quiet", false, "")
	fs.StringVar(&format, "format", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	is := image.Open(root)
	rec, err := findImage(is, fs.Arg(0))
	if err != nil {
		errorf("history: %v", err)
		return 1
	}
	rows, err := history(is, rec.Image)
	if err != nil {
		errorf("history: %v", err)
		return 1
	}
	if quiet {
		format = "{{.ID}}"
	}
	if format == "" || format == "table" {
		format = dockerfmt.HistoryTable
		if !human {
			format = dockerfmt.HistoryTableRaw
		}
	}
	now := time.Now()
	var views []any
	for _, r := range rows {
		views = append(views, &dockerfmt.HistoryContext{ImageID: cmp.Or(r.ID, "<missing>"), Created: r.Created.Local(), By: r.CreatedBy,
			Bytes: r.Size, Note: r.Comment, Trunc: !noTrunc, Human: human, Now: now})
	}
	if err := dockerfmt.Write(stdout, format, dockerfmt.HistoryHeader, views); err != nil {
		errorf("%v", err)
		return 1
	}
	return 0
}

// history lists an image's steps, newest first, giving each step that
// made a layer that layer's size. An image whose configuration records no
// history gets a step per layer.
func history(is *image.Store, img *image.Image) ([]historyRow, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	layerSize := func(i int) int64 {
		if i >= len(cf.RootFS.DiffIDs) {
			return 0
		}
		d := cf.RootFS.DiffIDs[i].String()
		if d == layer.EmptyDiffID {
			return 0
		}
		if n, err := is.Layers.DiffSize(d); err == nil {
			return n
		}
		var n int64
		if p, err := is.Layers.Path(d); err == nil {
			n = fileSize(p)
		}
		return n
	}
	var rows []historyRow
	if len(cf.History) == 0 {
		for i := range cf.RootFS.DiffIDs {
			rows = append(rows, historyRow{Size: layerSize(i)})
		}
		if len(rows) == 0 {
			rows = append(rows, historyRow{})
		}
		rows[len(rows)-1].Created = cf.Created.Time
	} else {
		next := 0
		for _, h := range cf.History {
			r := historyRow{Created: h.Created.Time, CreatedBy: h.CreatedBy, Comment: h.Comment}
			if !h.EmptyLayer {
				r.Size = layerSize(next)
				next++
			}
			rows = append(rows, r)
		}
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	rows[0].ID = img.ID()
	return rows, nil
}

// fileSize is a file's size, or 0 if it is not there.
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
