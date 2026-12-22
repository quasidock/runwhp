package buildcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	ocidigest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/storefile"
)

// A build's cache can be kept outside its store, for a build elsewhere to
// read. Its format is runwhp's own, not BuildKit's: an OCI image manifest,
// whose configuration lists the results of the build's steps, and the blob
// of each layer the cache holds; its layers are those blobs, gzipped tars.
// It lies in a registry, or in a directory laid out as an OCI image. The
// results alone can also go in the configuration of the image built, whose
// layers are then the cache's.
//
// A cache holds no base image's layers, which their own registry has; nor,
// of mode=min, any layer but the image's.

// ConfigType is the media type of a cache's configuration.
const ConfigType = "application/vnd.runwhp.buildcache.v1+json"

// InlineKey is where an image's configuration has its build's results.
const InlineKey = "io.runwhp.buildcache.v1"

// result is an Entry as a cache holds it.
type result struct {
	Key       string    `json:"key"`
	CreatedBy string    `json:"createdBy,omitempty"`
	DiffID    string    `json:"diffID,omitempty"`
	Created   time.Time `json:"created"`
}

// config is a cache's configuration, or an image's inline one, without
// Layers.
type config struct {
	Results []result          `json:"results"`
	Layers  []image.LayerBlob `json:"layers,omitempty"`
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// configOf is the configuration of a cache of entries, sorted, so that the
// same results make the same cache.
func configOf(entries []Entry) config {
	c := config{Results: []result{}}
	for _, e := range entries {
		c.Results = append(c.Results, result{e.Key, e.CreatedBy, e.DiffID, e.Created.UTC()})
	}
	slices.SortFunc(c.Results, func(a, b result) int { return strings.Compare(a.Key, b.Key) })
	return c
}

// Inline is the value of InlineKey for a build whose steps gave entries.
func Inline(entries []Entry) (json.RawMessage, error) { return json.Marshal(configOf(entries)) }

// Source is a cache loaded from a registry, a directory or an image: a
// build's CacheSource.
type Source struct {
	entries map[string]Entry
	blobs   map[string]image.LayerBlob // by diff ID
	fetch   func(ctx context.Context, b image.LayerBlob) error
}

// newSource is the cache c describes, whose layers fetch gets.
func newSource(c config, fetch func(context.Context, image.LayerBlob) error) (*Source, error) {
	s := &Source{entries: map[string]Entry{}, blobs: map[string]image.LayerBlob{}, fetch: fetch}
	for _, r := range c.Results {
		if !keyPattern.MatchString(r.Key) || r.DiffID != "" && !digestPattern.MatchString(r.DiffID) {
			return nil, fmt.Errorf("the cache is damaged: result %q, layer %q", r.Key, r.DiffID)
		}
		s.entries[r.Key] = Entry{Key: r.Key, CreatedBy: r.CreatedBy, DiffID: r.DiffID, Created: r.Created}
	}
	for _, b := range c.Layers {
		if !digestPattern.MatchString(b.DiffID) || !digestPattern.MatchString(b.Digest) {
			return nil, fmt.Errorf("the cache is damaged: layer %q, blob %q", b.DiffID, b.Digest)
		}
		s.blobs[b.DiffID] = b
	}
	return s, nil
}

// Lookup finds the result of the step of key.
func (s *Source) Lookup(key string) (Entry, bool) {
	e, ok := s.entries[key]
	return e, ok
}

// Has reports whether the cache holds the layer diffID.
func (s *Source) Has(diffID string) bool {
	_, ok := s.blobs[diffID]
	return ok
}

// Fetch puts the layer diffID into the store, checked against it.
func (s *Source) Fetch(ctx context.Context, diffID string) error {
	b, ok := s.blobs[diffID]
	if !ok {
		return fmt.Errorf("the cache does not hold layer %s", diffID)
	}
	return s.fetch(ctx, b)
}

// errNoCache is what spec names being no cache.
var errNoCache = errors.New("it holds no build cache: neither one runwhp exported, nor an image built with an inline one")

// Import loads the cache spec names, for builds on the store is, of
// platform p, which picks an image of an index. An image is its registry's,
// or if that cannot be read, the store's.
func Import(ctx context.Context, is *image.Store, spec Spec, p ocispec.Platform) (*Source, error) {
	if spec.Type == "local" {
		s, err := importDir(is, spec)
		if err != nil {
			return nil, fmt.Errorf("local cache import at %s: %w", spec.Dir, err)
		}
		return s, nil
	}
	s, err := importRef(ctx, is, spec.Ref, p)
	if err != nil && ctx.Err() == nil {
		if local, lerr := importStored(is, spec.Ref); lerr == nil {
			return local, nil
		}
	}
	return s, err
}

func importRef(ctx context.Context, is *image.Store, ref string, p ocispec.Platform) (*Source, error) {
	m, err := is.RemoteManifest(ctx, ref, p)
	if err != nil {
		return nil, err
	}
	fetch := func(ctx context.Context, b image.LayerBlob) error { return is.FetchBlob(ctx, m.Repo, b) }
	if m.ConfigType == ConfigType {
		var c config
		if err := json.Unmarshal(m.Config, &c); err != nil {
			return nil, fmt.Errorf("the cache is damaged: %w", err)
		}
		return newSource(c, fetch)
	}
	c, diffIDs, err := inlineOf(m.Config)
	if err != nil {
		return nil, err
	}
	if len(diffIDs) != len(m.Layers) {
		return nil, fmt.Errorf("the image has %d layers, its configuration %d", len(m.Layers), len(diffIDs))
	}
	for i, l := range m.Layers {
		l.DiffID = diffIDs[i]
		c.Layers = append(c.Layers, l)
	}
	return newSource(c, fetch)
}

// importStored is the inline cache of the store's own image ref, whose
// layers the store has.
func importStored(is *image.Store, ref string) (*Source, error) {
	img, err := is.Get(ref)
	if err != nil {
		return nil, err
	}
	raw, err := is.RawConfig(img)
	if err != nil {
		return nil, err
	}
	c, _, err := inlineOf(raw)
	if err != nil {
		return nil, err
	}
	return newSource(c, nil)
}

// inlineOf is the inline cache in an image's configuration, and the image's
// layers.
func inlineOf(raw []byte) (config, []string, error) {
	var img struct {
		Cache  *config         `json:"io.runwhp.buildcache.v1"`
		Moby   json.RawMessage `json:"moby.buildkit.cache.v0"`
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(raw, &img); err != nil {
		return config{}, nil, errNoCache
	}
	if img.Cache == nil {
		if img.Moby != nil {
			return config{}, nil, image.ErrBuildKitCache
		}
		return config{}, nil, errNoCache
	}
	img.Cache.Layers = nil
	return *img.Cache, img.RootFS.DiffIDs, nil
}

// layout is a directory laid out as an OCI image.
type layout struct{ dir string }

func (l layout) blobs() string { return filepath.Join(l.dir, "blobs", "sha256") }

func (l layout) blob(digest string) string {
	return filepath.Join(l.blobs(), strings.TrimPrefix(digest, "sha256:"))
}

// read is the blob of digest, checked.
func (l layout) read(digest string) ([]byte, error) {
	if !digestPattern.MatchString(digest) {
		return nil, fmt.Errorf("bad digest %q", digest)
	}
	data, err := os.ReadFile(l.blob(digest))
	if err != nil {
		return nil, err
	}
	if got := digestOf(data); got != digest {
		return nil, fmt.Errorf("blob %s has digest %s", digest, got)
	}
	return data, nil
}

func (l layout) write(data []byte) (string, error) {
	d := digestOf(data)
	return d, storefile.Replace(l.blob(d), data)
}

func (l layout) index() (ocispec.Index, error) {
	var idx ocispec.Index
	data, err := os.ReadFile(filepath.Join(l.dir, ocispec.ImageIndexFile))
	if err != nil {
		return idx, err
	}
	return idx, json.Unmarshal(data, &idx)
}

func tagOf(spec Spec) string {
	if spec.Tag != "" {
		return spec.Tag
	}
	return "latest"
}

// config is the configuration of the cache tagged tag.
func (l layout) config(tag string) (config, error) {
	var c config
	idx, err := l.index()
	if err != nil {
		return c, err
	}
	i := slices.IndexFunc(idx.Manifests, func(d ocispec.Descriptor) bool { return d.Annotations[ocispec.AnnotationRefName] == tag })
	if i < 0 {
		return c, fmt.Errorf("no cache is tagged %s", tag)
	}
	raw, err := l.read(string(idx.Manifests[i].Digest))
	if err != nil {
		return c, err
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return c, err
	}
	if m.Config.MediaType != ConfigType {
		if strings.Contains(string(raw), "vnd.buildkit.cacheconfig") {
			return c, image.ErrBuildKitCache
		}
		return c, errNoCache
	}
	if raw, err = l.read(string(m.Config.Digest)); err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

func importDir(is *image.Store, spec Spec) (*Source, error) {
	l := layout{spec.Dir}
	c, err := l.config(tagOf(spec))
	if err != nil {
		return nil, err
	}
	return newSource(c, func(ctx context.Context, b image.LayerBlob) error { return is.ReadBlob(ctx, l.blob(b.Digest), b) })
}

// Export is a cache to export.
type Export struct {
	Spec   Spec
	Images *image.Store
	// Steps are the build's results, and Layers its image's.
	Steps  []Entry
	Layers []string
	// From are the caches the build read, which may hold layers the store
	// lacks.
	From []*Source
	// Files gives the files of the store's layers order, from guests it
	// boots as they are read; it is closed once they are.
	Files func(order []string) (image.FileSource, func())
	Tmp   string
	// Log is told of the export's progress, a line at a time.
	Log func(format string, a ...any)
}

// Run exports the cache, and returns its manifest's digest. A layer the
// cache there was holds already is neither rebuilt nor written.
func (x *Export) Run(ctx context.Context) (string, error) {
	c := configOf(x.Steps)
	var want []string
	for _, r := range c.Results {
		if r.DiffID != "" && !slices.Contains(want, r.DiffID) && (x.Spec.Max || slices.Contains(x.Layers, r.DiffID)) {
			want = append(want, r.DiffID)
		}
	}
	x.Log("preparing build cache for export")
	if x.Spec.Type == "local" {
		return x.toDir(ctx, c, want)
	}
	return x.toRegistry(ctx, c, want)
}

// split divides the layers wanted into those there already, by has, and
// those to send, fetching what the store lacks from the caches the build
// read. A layer that is nowhere is left out: its results stay.
func (x *Export) split(ctx context.Context, want []string, has func(diffID string) (image.LayerBlob, bool)) (there []image.LayerBlob, send []string, err error) {
	for _, d := range want {
		if b, ok := has(d); ok {
			there = append(there, b)
			x.Log("layer %s already exists", d)
			continue
		}
		if !x.Images.Layers.Has(d) {
			fetched := false
			for _, s := range x.From {
				if s.Has(d) {
					if err := s.Fetch(ctx, d); err == nil {
						fetched = true
						break
					} else if ctx.Err() != nil {
						return nil, nil, ctx.Err()
					}
				}
			}
			if !fetched {
				x.Log("layer %s is left out: the caches imported do not hold it", d)
				continue
			}
		}
		send = append(send, d)
	}
	return there, send, nil
}

// finish is the configuration and manifest of the cache of c with layers.
func finish(c config, layers []image.LayerBlob) (cfg, manifest []byte, err error) {
	slices.SortFunc(layers, func(a, b image.LayerBlob) int { return strings.Compare(a.DiffID, b.DiffID) })
	c.Layers = layers
	if cfg, err = json.Marshal(c); err != nil {
		return nil, nil, err
	}
	manifest, err = image.OCIManifest(ConfigType, cfg, layers)
	return cfg, manifest, err
}

func (x *Export) toRegistry(ctx context.Context, c config, want []string) (string, error) {
	ref, err := name.ParseReference(x.Spec.Ref)
	if err != nil {
		return "", err
	}
	if _, ok := ref.(name.Digest); ok {
		return "", fmt.Errorf("cannot export a cache to a digest: %s", x.Spec.Ref)
	}
	repo := ref.Context()
	var old *Source
	if m, err := x.Images.RemoteManifest(ctx, x.Spec.Ref, ocispec.Platform{OS: "linux", Architecture: "amd64"}); err == nil && m.ConfigType == ConfigType {
		var oc config
		if json.Unmarshal(m.Config, &oc) == nil {
			old, _ = newSource(oc, nil)
		}
	}
	there, send, err := x.split(ctx, want, func(d string) (image.LayerBlob, bool) {
		if old == nil || !old.Has(d) {
			return image.LayerBlob{}, false
		}
		b := old.blobs[d]
		return b, x.Images.HasBlob(ctx, repo, b)
	})
	if err != nil {
		return "", err
	}
	if len(send) > 0 {
		src, done := x.Files(send)
		sent, err := x.Images.PushLayers(ctx, repo, send, src, x.Tmp, func(d, status string) { x.Log("writing layer %s: %s", d, strings.ToLower(status)) })
		done()
		if err != nil {
			return "", err
		}
		there = append(there, sent...)
	}
	cfg, manifest, err := finish(c, there)
	if err != nil {
		return "", err
	}
	digest, err := x.Images.PushOCIManifest(ctx, ref, ConfigType, cfg, manifest)
	if err != nil {
		return "", err
	}
	x.Log("writing cache image manifest %s done", digest)
	return digest, nil
}

func (x *Export) toDir(ctx context.Context, c config, want []string) (string, error) {
	l := layout{x.Spec.Dir}
	if err := os.MkdirAll(l.blobs(), 0o755); err != nil {
		return "", err
	}
	tag := tagOf(x.Spec)
	var old *Source
	if oc, err := l.config(tag); err == nil {
		old, _ = newSource(oc, nil)
	}
	there, send, err := x.split(ctx, want, func(d string) (image.LayerBlob, bool) {
		if old == nil || !old.Has(d) {
			return image.LayerBlob{}, false
		}
		b := old.blobs[d]
		fi, err := os.Stat(l.blob(b.Digest))
		return b, err == nil && fi.Size() == b.Size
	})
	if err != nil {
		return "", err
	}
	if len(send) > 0 {
		src, done := x.Files(send)
		defer done()
		for _, d := range send {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			b, err := x.Images.WriteBlob(l.blobs(), d, src)
			if err != nil {
				return "", err
			}
			x.Log("writing layer %s done", d)
			there = append(there, b)
		}
	}
	cfg, manifest, err := finish(c, there)
	if err != nil {
		return "", err
	}
	if _, err := l.write(cfg); err != nil {
		return "", err
	}
	digest, err := l.write(manifest)
	if err != nil {
		return "", err
	}
	// The other tags stay.
	idx, _ := l.index()
	idx.SchemaVersion, idx.MediaType = 2, ocispec.MediaTypeImageIndex
	idx.Manifests = slices.DeleteFunc(idx.Manifests, func(d ocispec.Descriptor) bool { return d.Annotations[ocispec.AnnotationRefName] == tag })
	idx.Manifests = append(idx.Manifests, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: ocidigest.FromBytes(manifest),
		Size: int64(len(manifest)), Annotations: map[string]string{ocispec.AnnotationRefName: tag}})
	data, err := json.Marshal(idx)
	if err != nil {
		return "", err
	}
	if err := storefile.Replace(filepath.Join(l.dir, ocispec.ImageLayoutFile), []byte(`{"imageLayoutVersion":"`+ocispec.ImageLayoutVersion+`"}`)); err != nil {
		return "", err
	}
	if err := storefile.Replace(filepath.Join(l.dir, ocispec.ImageIndexFile), data); err != nil {
		return "", err
	}
	x.Log("writing cache image manifest %s done", digest)
	return digest, nil
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
