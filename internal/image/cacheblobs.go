package image

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// What a build cache kept in a registry or a directory is made with: layers
// as gzipped blobs, going out and coming in one at a time, and manifests
// whose configuration is no image's.

// LayerBlob is a layer's gzipped tar, as a manifest names it.
type LayerBlob struct {
	DiffID string `json:"diffID"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

func (s *Store) options(ctx context.Context) []remote.Option {
	return append([]remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(Keychain)}, s.RemoteOptions...)
}

// PushLayers uploads the store's layers diffIDs to repo as Push does an
// image's: one the registry is known to have is neither rebuilt nor sent.
func (s *Store) PushLayers(ctx context.Context, repo name.Repository, diffIDs []string, src FileSource, tmp string, status PushStatus) ([]LayerBlob, error) {
	descs, err := s.pushLayers(ctx, repo, diffIDs, src, tmp, status)
	if err != nil {
		return nil, err
	}
	out := make([]LayerBlob, len(descs))
	for i, d := range descs {
		out[i] = LayerBlob{DiffID: diffIDs[i], Digest: d.Digest, Size: d.Size}
	}
	return out, nil
}

// HasBlob reports whether repo has b.
func (s *Store) HasBlob(ctx context.Context, repo name.Repository, b LayerBlob) bool {
	d, err := v1.NewHash(b.Digest)
	return err == nil && exists(repo, d, s.options(ctx))
}

// FetchBlob puts the layer whose blob b repo has into the store.
func (s *Store) FetchBlob(ctx context.Context, repo name.Repository, b LayerBlob) error {
	d, err := v1.NewHash(b.Digest)
	if err != nil {
		return err
	}
	l, err := remote.Layer(repo.Digest(d.String()), s.options(ctx)...)
	if err != nil {
		return err
	}
	return s.fetchLayer(ctx, repo, &sizedLayer{l, b.Size}, b.DiffID)
}

// sizedLayer is a layer whose size is known, and so not asked for.
type sizedLayer struct {
	v1.Layer
	size int64
}

func (l *sizedLayer) Size() (int64, error) { return l.size, nil }

// ReadBlob puts the layer whose blob b is the file path into the store.
func (s *Store) ReadBlob(ctx context.Context, path string, b LayerBlob) error {
	d, err := v1.NewHash(b.Digest)
	if err != nil {
		return err
	}
	_, err = s.storeLayer(ctx, &spoolLayer{path: path, diffID: b.DiffID, digest: d, size: b.Size}, b.DiffID)
	return err
}

// WriteBlob writes the store's layer diffID as a blob into the directory
// dir, named by its digest's hex, as an OCI layout names it. One that is
// there already stays.
func (s *Store) WriteBlob(dir, diffID string, src FileSource) (LayerBlob, error) {
	l, err := s.spool(diffID, src, dir)
	if err != nil {
		return LayerBlob{}, err
	}
	b := LayerBlob{DiffID: diffID, Digest: l.digest.String(), Size: l.size}
	dst := filepath.Join(dir, l.digest.Hex)
	if fi, err := os.Stat(dst); err == nil && fi.Size() == l.size {
		l.remove()
		return b, nil
	}
	if err := os.Rename(l.path, dst); err != nil {
		l.remove()
		return LayerBlob{}, err
	}
	return b, nil
}

// OCIManifest is an OCI image manifest of a configuration of media type
// configType, and layers.
func OCIManifest(configType string, config []byte, layers []LayerBlob) ([]byte, error) {
	d, _, err := v1.SHA256(bytes.NewReader(config))
	if err != nil {
		return nil, err
	}
	descs := []pushDescriptor{}
	for _, l := range layers {
		descs = append(descs, pushDescriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Size: l.Size, Digest: l.Digest})
	}
	return json.Marshal(struct {
		SchemaVersion int              `json:"schemaVersion"`
		MediaType     string           `json:"mediaType"`
		Config        pushDescriptor   `json:"config"`
		Layers        []pushDescriptor `json:"layers"`
	}{2, ocispec.MediaTypeImageManifest, pushDescriptor{MediaType: configType, Size: int64(len(config)), Digest: d.String()}, descs})
}

// PushOCIManifest puts manifest, which OCIManifest made of config, at ref,
// whose repository has its layers, and returns its digest.
func (s *Store) PushOCIManifest(ctx context.Context, ref name.Reference, configType string, config, manifest []byte) (string, error) {
	opts := s.options(ctx)
	d, _, err := v1.SHA256(bytes.NewReader(config))
	if err != nil {
		return "", err
	}
	if !exists(ref.Context(), d, opts) {
		if err := remote.WriteLayer(ref.Context(), &memLayer{data: config, digest: d, mediaType: types.MediaType(configType)}, opts...); err != nil {
			return "", fmt.Errorf("pushing the configuration: %w", err)
		}
	}
	if err := remote.Put(ref, rawOCIManifest{rawManifest(manifest)}, opts...); err != nil {
		return "", fmt.Errorf("pushing the manifest: %w", err)
	}
	return digestOf(manifest), nil
}

// rawOCIManifest is a rawManifest of an OCI image.
type rawOCIManifest struct{ rawManifest }

func (rawOCIManifest) MediaType() (types.MediaType, error) { return types.OCIManifestSchema1, nil }

// Manifest is a manifest a registry has, and its configuration.
type Manifest struct {
	Repo       name.Repository
	ConfigType string
	Config     []byte
	Layers     []LayerBlob // without diff IDs
}

// ErrBuildKitCache is RemoteManifest finding a cache BuildKit exported.
var ErrBuildKitCache = errors.New("the cache is BuildKit's, whose format runwhp cannot read")

// buildKitCache is in the media type of a BuildKit cache's configuration.
const buildKitCache = "vnd.buildkit.cacheconfig"

// RemoteManifest returns the manifest ref names, or of an index, the one
// of platform p, with its configuration.
func (s *Store) RemoteManifest(ctx context.Context, ref string, p ocispec.Platform) (*Manifest, error) {
	r, err := normalize(ref)
	if err != nil {
		return nil, err
	}
	opts := s.options(ctx)
	img, err := s.remoteImage(r, &p, opts)
	if err != nil {
		var nm *NoMatchError
		if errors.As(err, &nm) {
			// BuildKit's caches are indexes with no platforms.
			if d, derr := remote.Get(r, opts...); derr == nil && bytes.Contains(d.Manifest, []byte(buildKitCache)) {
				return nil, ErrBuildKitCache
			}
		}
		return nil, err
	}
	m, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	if bytes.Contains([]byte(m.Config.MediaType), []byte(buildKitCache)) {
		return nil, ErrBuildKitCache
	}
	raw, err := img.RawConfigFile()
	if err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	out := &Manifest{Repo: r.Context(), ConfigType: string(m.Config.MediaType), Config: raw}
	for _, l := range m.Layers {
		out.Layers = append(out.Layers, LayerBlob{Digest: l.Digest.String(), Size: l.Size})
	}
	return out, nil
}
