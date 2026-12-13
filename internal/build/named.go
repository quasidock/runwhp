package build

import (
	"archive/tar"
	"context"
	"io"
	"strings"
	"time"

	"github.com/distribution/reference"

	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/buildcache"
)

// NamedContext is a --build-context: a directory, or an image. It stands
// for a FROM, COPY --from or RUN --mount from= of its name, in place of a
// stage of that name or an image, as BuildKit's named contexts do.
type NamedContext struct {
	// Dir is a directory's context, less what its own .dockerignore
	// excludes.
	Dir *Context
	// Image is an image's reference, as docker-image:// gives it.
	Image string
}

// exporterComment marks history entries BuildKit's image exporter makes
// itself, as for a layer no Dockerfile step made.
const exporterComment = "buildkit.exporter.image.v0"

// named is the named context of name, a FROM or --from name: matched in
// the familiar form, case and all, as BuildKit matches it.
func (b *builder) named(name string) (NamedContext, bool) {
	if len(b.o.Contexts) == 0 {
		return NamedContext{}, false
	}
	// As BuildKit's dockerui looks a name up: in its familiar form,
	// without :latest. A name that is no reference has no context.
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return NamedContext{}, false
	}
	nc, ok := b.o.Contexts[strings.TrimSuffix(reference.FamiliarString(named), ":latest")]
	return nc, ok && (nc.Dir != nil || nc.Image != "")
}

// localBase makes s, a stage FROM a directory's named context, an image of
// one layer, the directory's files, as BuildKit makes a local source the
// stage's root: its history entry is "local source for NAME", by the
// exporter. The layer is kept in the cache, by what the files hold.
func (b *builder) localBase(s *stage) error {
	c := s.local
	sum, err := c.hash("/")
	if err != nil {
		return err
	}
	msg := "local source for " + s.inst.BaseName
	key := digestString("local", sum)
	entry, hit := b.cache.Get(key)
	if hit && entry.DiffID != "" && !b.w.HasLayer(entry.DiffID) {
		hit = false
	}
	// BuildKit's vertex for reading a directory's context.
	vertex := "[context " + s.inst.BaseName + "] load from client"
	if !hit || b.o.NoCache {
		v := b.progress.start(vertex)
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(contextTar(c, pw)) }()
		l, err := b.w.Import(pr)
		pr.Close()
		v.End(err)
		if err != nil {
			return err
		}
		created := b.now().UTC()
		if hit && entry.DiffID == l.DiffID {
			created = entry.Created
		}
		entry = buildcache.Entry{Key: key, CreatedBy: msg, DiffID: l.DiffID, Created: created}
	} else {
		b.progress.cached(vertex)
	}
	entry.Used = b.now().UTC()
	if err := b.cache.Put(entry); err != nil {
		return err
	}
	s.img = emptyImage(s.platform)
	created := entry.Created
	h := ocispecs.History{CreatedBy: msg, Comment: exporterComment, Created: &created}
	if entry.DiffID == "" {
		h.EmptyLayer = true
	} else {
		s.img.RootFS.DiffIDs = append(s.img.RootFS.DiffIDs, digestOf(entry.DiffID))
	}
	s.img.History = append(s.img.History, h)
	s.baseHistory = len(s.img.History)
	s.key = digestString(key, entry.DiffID)
	return nil
}

// contextTar writes the files of c, less its root, as a layer's tar.
func contextTar(c *Context, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := c.walk(context.Background(), "/", func(name string, hdr *tar.Header, open func() (io.ReadCloser, error)) error {
		if name == "." {
			return nil
		}
		h := *hdr
		h.Name = name
		if h.Typeflag == tar.TypeDir {
			h.Name += "/"
		}
		h.ModTime = h.ModTime.Truncate(time.Microsecond)
		if err := tw.WriteHeader(&h); err != nil {
			return err
		}
		if open == nil {
			return nil
		}
		f, err := open()
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}
