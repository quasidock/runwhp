// Package image pulls OCI images from registries and keeps a local record of
// each image: its manifest digest, its configuration, and its layers as ext4
// images in a layer.Store.
package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/layer"
	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/storefile"
)

// Store is the local image cache.
type Store struct {
	Root   string // holds images/ and layers/
	Layers *layer.Store
	// Progress receives one line per pull step. nil discards them. Layers
	// are fetched concurrently; the store serializes its writes.
	Progress io.Writer
	// Events, if set, receives each step of a pull as it happens, for a
	// client that shows progress as Docker's does. It may be called from
	// several goroutines at once.
	Events func(PullEvent)
	// Remote options, for tests.
	RemoteOptions []remote.Option

	progressMu sync.Mutex
}

// Open returns the store under root, creating nothing until it is written.
func Open(root string) *Store {
	return &Store{
		Root:   root,
		Layers: &layer.Store{Dir: filepath.Join(root, "layers"), Tmp: filepath.Join(root, "tmp")},
	}
}

// Image is what an image record holds: an image pulled, loaded, imported
// or tagged.
type Image struct {
	// Ref is the normalized reference the image was pulled, loaded, imported
	// or tagged as, or sha256:<id> for an image loaded or imported without
	// one; see Untagged.
	Ref string `json:"ref"`
	// Digest is the registry manifest's digest, or empty for an image that
	// did not come from a registry by this reference: one loaded, imported
	// or tagged.
	Digest string `json:"digest"`
	// ConfigDigest is the configuration blob's digest, as the manifest names
	// it: the image's ID, as Docker shows it. Records written before
	// iteration 12 lack it.
	ConfigDigest string `json:"configDigest,omitempty"`
	// RepoDigests are the manifests runwhp push wrote of the image, as
	// REPOSITORY@DIGEST, besides Digest.
	RepoDigests []string `json:"repoDigests,omitempty"`
	// Config is the image configuration. The record holds it re-indented,
	// so its bytes are not the blob's.
	Config json.RawMessage `json:"config"`
}

// ID is the image's ID: its configuration's digest. A record without one
// has it worked out from the configuration it holds, compacted, which gives
// the blob's bytes back for every configuration written compactly with
// nothing JSON escapes for HTML, as registries' images are.
func (img *Image) ID() string {
	if img.ConfigDigest != "" {
		return img.ConfigDigest
	}
	var b bytes.Buffer
	if json.Compact(&b, img.Config) != nil {
		b.Reset()
		b.Write(img.Config)
	}
	sum := sha256.Sum256(b.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Created is when the image was built, as its configuration says, or zero.
func (img *Image) Created() time.Time {
	cf, err := img.ConfigFile()
	if err != nil {
		return time.Time{}
	}
	return cf.Created.Time
}

// ConfigFile parses the image configuration.
func (img *Image) ConfigFile() (*v1.ConfigFile, error) {
	var cf v1.ConfigFile
	if err := json.Unmarshal(img.Config, &cf); err != nil {
		return nil, fmt.Errorf("image %s: bad configuration: %w", img.Ref, err)
	}
	return &cf, nil
}

// Platform is the platform the image's configuration names, as it names
// it: Docker Hub's arm64 images say linux/arm64/v8. One whose configuration
// names none is linux/amd64's.
func (img *Image) Platform() ocispec.Platform {
	cf, err := img.ConfigFile()
	if err != nil {
		return platform.Default
	}
	return ConfigPlatform(cf)
}

// ConfigPlatform is the platform an image configuration names.
func ConfigPlatform(cf *v1.ConfigFile) ocispec.Platform {
	if cf.Architecture == "" {
		return platform.Default
	}
	return ocispec.Platform{OS: cmpOr(cf.OS, "linux"), Architecture: cf.Architecture, Variant: cf.Variant, OSVersion: cf.OSVersion}
}

// checkSystem refuses an image of a system no guest of runwhp's runs: all
// but Linux, of any architecture, and FreeBSD of amd64.
func checkSystem(p ocispec.Platform) error {
	switch p = platform.Normalize(p); {
	case p.OS == "linux" || p.OS == "freebsd" && p.Architecture == "amd64":
		return nil
	case p.OS == "freebsd":
		return fmt.Errorf("a FreeBSD image of architecture %q cannot be used on this platform: runwhp runs freebsd/amd64", p.Architecture)
	}
	return fmt.Errorf("image operating system %q cannot be used on this platform", p.OS)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// PlatformError is an image found that is not of the platform asked for,
// as Docker's daemon answers it, with 404, so that its CLI pulls the
// platform asked for.
type PlatformError struct {
	Ref        string // the reference as given
	Have, Want ocispec.Platform
}

func (e *PlatformError) Error() string {
	return fmt.Sprintf("image with reference %s was found but its platform (%s) does not match the specified platform (%s)",
		e.Ref, platform.Format(e.Have), platform.Format(e.Want))
}

func (e *PlatformError) Is(target error) bool { return target == ErrNotPresent }

// NoMatchError is an index with no image of the platform asked for, in
// Docker's words.
type NoMatchError struct{ Want ocispec.Platform }

func (e *NoMatchError) Error() string {
	return fmt.Sprintf("no matching manifest for %s in the manifest list entries", platform.Format(e.Want))
}

// Layers returns the diffIDs of the layers that hold files, bottom first.
func (img *Image) Layers() ([]string, error) {
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, h := range cf.RootFS.DiffIDs {
		if s := h.String(); s != layer.EmptyDiffID {
			out = append(out, s)
		}
	}
	return out, nil
}

// Policy says when Ensure contacts the registry.
type Policy string

const (
	PullMissing Policy = "missing"
	PullAlways  Policy = "always"
	PullNever   Policy = "never"
)

func ParsePolicy(s string) (Policy, error) {
	switch p := Policy(s); p {
	case PullMissing, PullAlways, PullNever:
		return p, nil
	}
	return "", fmt.Errorf("pull policy must be missing, always or never, not %q", s)
}

// ErrNotPresent means the image is not in the local store.
var ErrNotPresent = errors.New("image not present locally")

// notPresentError is ErrNotPresent for an image a pull was not allowed to
// fetch.
type notPresentError struct{ ref string }

func (e *notPresentError) Error() string {
	return fmt.Sprintf("image %s is not present locally and --pull=never was given", e.ref)
}

func (e *notPresentError) Is(target error) bool { return target == ErrNotPresent }

func normalize(ref string) (name.Reference, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, fmt.Errorf("invalid image reference %q: %w", ref, err)
	}
	return r, nil
}

func (s *Store) recordPath(ref name.Reference) string { return s.recordAt(ref.Name()) }

func (s *Store) recordAt(name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(s.Root, "images", hex.EncodeToString(sum[:])+".json")
}

// recordFile is the file of the record of ref: a reference, normalized
// here, or an untagged image's sha256:<id>.
func (s *Store) recordFile(ref string) (string, error) {
	if Untagged(ref) {
		return s.recordAt(ref), nil
	}
	r, err := normalize(ref)
	if err != nil {
		return "", err
	}
	return s.recordPath(r), nil
}

func (s *Store) progressf(format string, a ...any) {
	if s.Progress == nil {
		return
	}
	line := fmt.Sprintf(format+"\n", a...)
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	io.WriteString(s.Progress, line)
}

// Get returns the local record of ref if it and all its layers are present.
func (s *Store) Get(ref string) (*Image, error) {
	path, err := s.recordFile(ref)
	if err != nil {
		return nil, err
	}
	return s.getAt(path, ref)
}

// Ensure returns the image, pulling it as the policy allows.
func (s *Store) Ensure(ctx context.Context, ref string, policy Policy) (*Image, error) {
	return s.EnsurePlatform(ctx, ref, policy, nil)
}

// EnsurePlatform is Ensure for an image of want's platform. A record of
// another platform is pulled again for want, unless the policy is never,
// which fails with a PlatformError, as Docker's run pulls once its create
// has been told the image it found is not of the platform asked for. want
// nil takes a record of any platform, and pulls the host's.
func (s *Store) EnsurePlatform(ctx context.Context, ref string, policy Policy, want *ocispec.Platform) (*Image, error) {
	return s.ensurePlatform(ctx, ref, policy, want, s.pull)
}

// pullFunc is pull, or stands in for it.
type pullFunc func(ctx context.Context, ref string, want *ocispec.Platform, at string) (*Image, error)

func (s *Store) ensurePlatform(ctx context.Context, ref string, policy Policy, want *ocispec.Platform, pull pullFunc) (*Image, error) {
	if policy != PullAlways {
		img, err := s.Get(ref)
		if err != nil && errors.Is(err, ErrNotPresent) {
			// An image ID, or a prefix of one, as `docker run` takes it.
			if recs, ferr := s.Find(ref); ferr == nil && recs[0].Complete {
				img, err = recs[0].Image, nil
			}
		}
		if err != nil && !errors.Is(err, ErrNotPresent) {
			return nil, err
		}
		if err == nil {
			if want == nil || platform.Strict(*want).Match(img.Platform()) {
				return img, nil
			}
			if policy == PullNever {
				return nil, &PlatformError{Ref: ref, Have: img.Platform(), Want: *want}
			}
		} else if policy == PullNever {
			return nil, &notPresentError{ref}
		}
	}
	img, err := pull(ctx, ref, want, "")
	if err != nil {
		return nil, err
	}
	// One image, not an index, is pulled whatever its platform; Docker's
	// create then refuses it.
	if want != nil && !platform.Strict(*want).Match(img.Platform()) {
		return nil, &PlatformError{Ref: ref, Have: img.Platform(), Want: *want}
	}
	return img, nil
}

// Pull fetches ref's image for the host, as PullPlatform does without a
// platform.
func (s *Store) Pull(ctx context.Context, ref string) (*Image, error) {
	return s.PullPlatform(ctx, ref, nil)
}

// PullPlatform fetches ref's image for want, or for the host if want is
// nil: of an index, the image whose platform serves want best, as Docker
// picks one, or a NoMatchError; of one image, that image, whatever its
// platform, as Docker pulls it. It converts any layers not yet in the layer
// store, and records the image under ref, in place of what ref named.
func (s *Store) PullPlatform(ctx context.Context, ref string, want *ocispec.Platform) (*Image, error) {
	return s.pull(ctx, ref, want, "")
}

// pull is PullPlatform, recording the image at the record file at, or
// under ref if at is empty.
func (s *Store) pull(ctx context.Context, ref string, want *ocispec.Platform, at string) (*Image, error) {
	p, err := s.resolve(ctx, ref, want, at)
	if err != nil {
		return nil, err
	}
	if err := p.Complete(ctx); err != nil {
		return nil, err
	}
	return p.Image, nil
}

// Pending is an image whose manifest and configuration a registry gave,
// with nothing in the store yet: Complete makes a pull of it. A tag that
// moves meanwhile changes nothing.
type Pending struct {
	*Image
	s      *Store
	ref    name.Reference
	cf     *v1.ConfigFile
	layers []v1.Layer
	at     string // the record file
}

// resolve is the first half of pull: ctx, which it asks the registry with,
// must outlive the second.
func (s *Store) resolve(ctx context.Context, ref string, want *ocispec.Platform, at string) (*Pending, error) {
	r, err := normalize(ref)
	if err != nil {
		return nil, err
	}
	opts := append([]remote.Option{
		remote.WithContext(ctx),
		remote.WithAuthFromKeychain(Keychain),
	}, s.RemoteOptions...)
	s.progressf("pulling %s", r.Name())
	remoteImg, err := s.remoteImage(r, want, opts)
	if err != nil {
		var nm *NoMatchError
		if errors.As(err, &nm) {
			return nil, err
		}
		return nil, fmt.Errorf("pulling %s: %w", r.Name(), err)
	}
	digest, err := remoteImg.Digest()
	if err != nil {
		return nil, err
	}
	raw, err := remoteImg.RawConfigFile()
	if err != nil {
		return nil, fmt.Errorf("pulling %s: configuration: %w", r.Name(), err)
	}
	configDigest, err := remoteImg.ConfigName()
	if err != nil {
		return nil, fmt.Errorf("pulling %s: configuration: %w", r.Name(), err)
	}
	img := &Image{Ref: r.Name(), Digest: digest.String(), ConfigDigest: configDigest.String(), Config: raw}
	cf, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	if err := checkSystem(ConfigPlatform(cf)); err != nil {
		return nil, fmt.Errorf("pulling %s: %w", r.Name(), err)
	}

	layers, err := remoteImg.Layers()
	if err != nil {
		return nil, err
	}
	if len(layers) != len(cf.RootFS.DiffIDs) {
		return nil, fmt.Errorf("image %s lists %d layers but its configuration has %d diffIDs",
			r.Name(), len(layers), len(cf.RootFS.DiffIDs))
	}
	if at == "" {
		at = s.recordPath(r)
	}
	return &Pending{Image: img, s: s, ref: r, cf: cf, layers: layers, at: at}, nil
}

// Complete fetches the image's layers the store lacks, and records it.
func (p *Pending) Complete(ctx context.Context) error {
	s, img, r, cf := p.s, p.Image, p.ref, p.cf
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		sem      = make(chan struct{}, 3)
	)
	for i := range p.layers {
		diffID := cf.RootFS.DiffIDs[i].String()
		if s.Layers.Has(diffID) {
			s.event(PullEvent{Layer: diffID, Phase: PullExists})
		} else if diffID != layer.EmptyDiffID {
			s.event(PullEvent{Layer: diffID, Phase: PullWaiting})
		}
	}
	repo := r.Context()
	for i, l := range p.layers {
		diffID := cf.RootFS.DiffIDs[i].String()
		if diffID == layer.EmptyDiffID {
			continue
		}
		if s.Layers.Has(diffID) {
			s.knownSource(repo, l, diffID)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := s.fetchLayer(ctx, repo, l, diffID); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	if err := s.PutBlob(img.ConfigDigest, img.Config); err != nil {
		return fmt.Errorf("pulling %s: configuration: %w", r.Name(), err)
	}
	if err := s.writeRecordAt(p.at, img); err != nil {
		return err
	}
	s.event(PullEvent{Phase: PullDigest, Digest: img.Digest})
	s.progressf("pulled %s (%s)", r.Name(), img.Digest)
	return nil
}

// remoteImage is r's image: of an index, want's, or the host's if want is
// nil, chosen as containerd's Only matcher ranks them.
func (s *Store) remoteImage(r name.Reference, want *ocispec.Platform, opts []remote.Option) (v1.Image, error) {
	d, err := remote.Get(r, opts...)
	if err != nil {
		return nil, err
	}
	if !d.MediaType.IsIndex() {
		return d.Image()
	}
	idx, err := d.ImageIndex()
	if err != nil {
		return nil, err
	}
	im, err := idx.IndexManifest()
	if err != nil {
		return nil, err
	}
	m, named := platform.Only(platform.Host()), platform.Default
	if want != nil {
		m, named = platform.Only(*want), *want
	}
	var pick *v1.Descriptor
	best := -1
	for i, c := range im.Manifests {
		if c.Platform == nil || !c.MediaType.IsImage() {
			continue
		}
		p := ocispec.Platform{OS: c.Platform.OS, Architecture: c.Platform.Architecture, Variant: c.Platform.Variant, OSVersion: c.Platform.OSVersion}
		if rank := m.Rank(p); rank >= 0 && (best < 0 || rank < best) {
			pick, best = &im.Manifests[i], rank
		}
	}
	if pick == nil {
		return nil, &NoMatchError{Want: named}
	}
	return idx.Image(pick.Digest)
}

// fetchLayer fetches the layer l of repo, whose diffID is diffID, and
// stores it, and its blob as a source of it once both digests have been
// checked.
func (s *Store) fetchLayer(ctx context.Context, repo name.Repository, l v1.Layer, diffID string) error {
	checked, err := s.storeLayer(ctx, l, diffID)
	if err != nil {
		return err
	}
	if checked {
		digest, _ := l.Digest()
		mt, _ := l.MediaType()
		n, _ := l.Size()
		if err := s.Layers.AddSource(diffID, layer.Source{Digest: digest.String(), Size: n, MediaType: string(mt),
			Registry: repo.RegistryStr(), Repository: repo.RepositoryStr()}); err != nil {
			s.progressf("  %.19s  not recording its source: %v", diffID, err)
		}
	}
	s.event(PullEvent{Layer: diffID, Phase: PullDone})
	return nil
}

// storeLayer stores the layer l, whose diffID is diffID, and reports
// whether its blob had the digest l names.
func (s *Store) storeLayer(ctx context.Context, l v1.Layer, diffID string) (checked bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	size, _ := l.Size()
	s.progressf("  %.19s  fetching %.1f MB and converting to ext4", diffID, float64(size)/1e6)
	// The compressed bytes are hashed as they come, and counted, for a
	// client's progress, and decompressed here.
	compressed, err := l.Compressed()
	if err != nil {
		return false, fmt.Errorf("layer %s: %w", diffID, err)
	}
	defer compressed.Close()
	h := sha256.New()
	var r io.Reader = io.TeeReader(compressed, h)
	if s.Events != nil {
		r = &progressReader{r: r, report: func(n int64) {
			s.event(PullEvent{Layer: diffID, Phase: PullDownloading, Current: n, Total: size})
		}}
	}
	rc, err := Decompress(r)
	if err != nil {
		return false, fmt.Errorf("layer %s: %w", diffID, err)
	}
	defer rc.Close()
	if _, err := s.Layers.Put(diffID, rc); err != nil {
		return false, err
	}
	// What follows the compressed stream's end, if anything, is part of
	// the blob, and of its digest.
	if _, err := io.Copy(io.Discard, r); err != nil {
		return false, fmt.Errorf("layer %s: %w", diffID, err)
	}
	digest, _ := l.Digest()
	return "sha256:"+hex.EncodeToString(h.Sum(nil)) == digest.String(), nil
}

// knownSource records repo as a source of the layer l, which the store has
// already, when the blob l names is one recorded for it: then both its
// digests were checked as it was fetched before. A blob of the layer that
// was never fetched, compressed otherwise, is not recorded.
func (s *Store) knownSource(repo name.Repository, l v1.Layer, diffID string) {
	digest, err := l.Digest()
	if err != nil {
		return
	}
	srcs, _ := s.Layers.Sources(diffID)
	for _, src := range srcs {
		if src.Digest == digest.String() {
			if src.Registry != repo.RegistryStr() || src.Repository != repo.RepositoryStr() {
				src.Registry, src.Repository = repo.RegistryStr(), repo.RepositoryStr()
				s.Layers.AddSource(diffID, src)
			}
			return
		}
	}
}

func (s *Store) writeRecordAt(path string, img *Image) error {
	data, err := json.MarshalIndent(img, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Runs pulling the same image at once each write a record of their
	// own, and others may be reading the one they replace.
	return storefile.Replace(path, data)
}

// Normalize is ref's full name, as records are named: docker.io/library
// and :latest made explicit.
func Normalize(ref string) (string, error) {
	r, err := normalize(ref)
	if err != nil {
		return "", err
	}
	return r.Name(), nil
}

// PullEvent is a step of a pull.
type PullEvent struct {
	Layer string // the layer's diffID; empty for the image's own steps
	Phase string
	// Current and Total are a downloading layer's compressed bytes, so
	// far and in all.
	Current, Total int64
	Digest         string // PullDigest's: the image's manifest digest
}

// Pull phases: a layer already in the store, one waiting its turn, one
// downloading, as it is decompressed and converted, and one done; and the
// image's digest, last.
const (
	PullExists      = "exists"
	PullWaiting     = "waiting"
	PullDownloading = "downloading"
	PullDone        = "done"
	PullDigest      = "digest"
)

func (s *Store) event(e PullEvent) {
	if s.Events != nil {
		s.Events(e)
	}
}

// progressReader reports how many bytes it has read, at most every
// 512 KiB and at its end.
type progressReader struct {
	r        io.Reader
	n, last  int64
	report   func(int64)
	reported bool
}

func (c *progressReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n-c.last >= 512<<10 || err != nil && !c.reported {
		c.last = c.n
		c.reported = err != nil
		c.report(c.n)
	}
	return n, err
}
