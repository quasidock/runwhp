package kernel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	"crypto/sha256"

	"github.com/google/go-containerregistry/pkg/authn"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/quasidock/runwhp/internal/boot"
)

// FreeBSDEnv names a directory that holds FreeBSD's files, FreeBSDKernel
// and FreeBSDRescue, to boot in place of the build runwhp is pinned to: for
// development.
const FreeBSDEnv = "RUNWHP_FREEBSD"

// FreeBSD's files, as its release has them, byte for byte. runwhp publishes
// them itself because FreeBSD's download server drops a release as it goes
// out of support, and because the sets they come in are far larger.
const (
	// FreeBSDKernel is the kernel, GENERIC.
	FreeBSDKernel = "kernel"
	// FreeBSDRescue is /rescue's program, which is newfs, fsck_ffs and many
	// others by the name it is started with.
	FreeBSDRescue = "rescue"
)

// Media types of FreeBSD's artifact. runwhp downloads the kernel and the
// rescue program, both gzipped; the licence and the source they were built
// from are there with them.
const (
	FreeBSDArtifactType = "application/vnd.quasidock.runwhp.freebsd.v1"

	MediaFreeBSDKernel  = types.MediaType("application/vnd.quasidock.runwhp.freebsd.kernel.v1+gzip")
	MediaFreeBSDRescue  = types.MediaType("application/vnd.quasidock.runwhp.freebsd.rescue.v1+gzip")
	MediaFreeBSDLicence = types.MediaType("application/vnd.quasidock.runwhp.freebsd.copyright.v1")
	MediaFreeBSDSource  = types.MediaType("application/vnd.quasidock.runwhp.freebsd.source.v1.tar+xz")
)

// The annotations that say what is in the gzipped layers: two builds with
// the same are the same, whatever compressed them.
const (
	freebsdNS        = "io.github.quasidock.runwhp.freebsd."
	FreeBSDKernelSum = freebsdNS + "kernel.sha256"
	FreeBSDRescueSum = freebsdNS + "rescue.sha256"
)

// maxFreeBSDFile bounds a file, unpacked.
const maxFreeBSDFile = 128 << 20

// FreeBSDArtifact is a release of FreeBSD, as freebsd/fetch.sh unpacks it.
type FreeBSDArtifact struct {
	Kernel, Rescue, Licence, Source []byte
	Annotations                     map[string]string
}

// Manifest returns the artifact's manifest and its blobs, configuration
// first.
func (a *FreeBSDArtifact) Manifest() ([]byte, []v1.Layer, error) {
	if len(a.Kernel) == 0 || len(a.Rescue) == 0 || len(a.Licence) == 0 || len(a.Source) == 0 {
		return nil, nil, fmt.Errorf("FreeBSD's artifact is incomplete")
	}
	if _, err := boot.ParsePVH(bytes.NewReader(a.Kernel)); err != nil {
		return nil, nil, err
	}
	config := static.NewLayer(emptyConfig, types.OCIEmptyJSON)
	m := v1.Manifest{SchemaVersion: 2, MediaType: types.OCIManifestSchema1, ArtifactType: FreeBSDArtifactType, Annotations: maps.Clone(a.Annotations)}
	if m.Annotations == nil {
		m.Annotations = map[string]string{}
	}
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	m.Annotations[FreeBSDKernelSum], m.Annotations[FreeBSDRescueSum] = sum(a.Kernel), sum(a.Rescue)
	var err error
	if m.Config, err = describe(config, nil); err != nil {
		return nil, nil, err
	}
	blobs := []v1.Layer{config}
	for _, p := range []struct {
		data  []byte
		media types.MediaType
		title string
		zip   bool
	}{
		{a.Kernel, MediaFreeBSDKernel, FreeBSDKernel + ".gz", true},
		{a.Rescue, MediaFreeBSDRescue, FreeBSDRescue + ".gz", true},
		{a.Licence, MediaFreeBSDLicence, "COPYRIGHT", false},
		{a.Source, MediaFreeBSDSource, "src.txz", false},
	} {
		data := p.data
		if p.zip {
			var b bytes.Buffer
			w, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
			w.Write(data)
			if err := w.Close(); err != nil {
				return nil, nil, err
			}
			data = b.Bytes()
		}
		l := static.NewLayer(data, p.media)
		d, err := describe(l, map[string]string{titleAnnotation: p.title})
		if err != nil {
			return nil, nil, err
		}
		m.Layers, blobs = append(m.Layers, d), append(blobs, l)
	}
	raw, err := json.Marshal(m)
	return raw, blobs, err
}

// FreeBSD is where a FreeBSD guest's files are.
type FreeBSD struct{ Kernel, Rescue string }

func freeBSDIn(dir string) *FreeBSD {
	return &FreeBSD{Kernel: filepath.Join(dir, FreeBSDKernel), Rescue: filepath.Join(dir, FreeBSDRescue)}
}

func (f *FreeBSD) check() error {
	for _, p := range []string{f.Kernel, f.Rescue} {
		if _, err := os.Stat(p); err != nil {
			return err
		}
	}
	return nil
}

// EnsureFreeBSD returns the files of the FreeBSD build p, fetching it first
// if it is not in the store and allowFetch is true, or those FreeBSDEnv
// names.
func (s *Store) EnsureFreeBSD(ctx context.Context, p Pin, allowFetch bool) (*FreeBSD, error) {
	if dir := os.Getenv(FreeBSDEnv); dir != "" {
		f := freeBSDIn(dir)
		if err := f.check(); err != nil {
			return nil, fmt.Errorf("%s: %w", FreeBSDEnv, err)
		}
		return f, nil
	}
	ref, err := p.Reference()
	if err != nil {
		return nil, err
	}
	dir, err := s.Dir(p.Digest)
	if err != nil {
		return nil, err
	}
	f := freeBSDIn(dir)
	if f.check() == nil {
		return f, nil
	}
	if !allowFetch {
		return nil, fmt.Errorf("FreeBSD's kernel %s: %w", p, ErrNotPresent)
	}
	fail := func(err error) (*FreeBSD, error) { return nil, fmt.Errorf("pulling FreeBSD %s: %w", p, err) }
	s.progressf("pulling FreeBSD's kernel %s (%s)", p, p.Repository)
	opts := append([]remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous)}, s.RemoteOptions...)
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return fail(err)
	}
	if sum := sha256.Sum256(desc.Manifest); "sha256:"+hex.EncodeToString(sum[:]) != p.Digest {
		return fail(fmt.Errorf("manifest does not match its digest"))
	}
	var m v1.Manifest
	if err := json.Unmarshal(desc.Manifest, &m); err != nil {
		return fail(fmt.Errorf("bad manifest: %w", err))
	}
	if m.ArtifactType != FreeBSDArtifactType {
		return fail(fmt.Errorf("not runwhp's FreeBSD (artifact type %q)", m.ArtifactType))
	}
	// The rescue program first: the build is there once its kernel is.
	for _, part := range []struct {
		media types.MediaType
		dst   string
		sum   string
	}{{MediaFreeBSDRescue, f.Rescue, m.Annotations[FreeBSDRescueSum]}, {MediaFreeBSDKernel, f.Kernel, m.Annotations[FreeBSDKernelSum]}} {
		layer, err := onlyLayer(&m, part.media, filepath.Base(part.dst), maxFreeBSDFile)
		if err != nil {
			return fail(err)
		}
		s.progressf("  %.19s  fetching %.1f MB", layer.Digest, float64(layer.Size)/1e6)
		blob, err := remote.Layer(ref.Context().Digest(layer.Digest.String()), opts...)
		if err != nil {
			return fail(err)
		}
		if err := s.retry(ctx, layer, func() error {
			return s.save(blob, layer, part.dst, func(data []byte) ([]byte, error) { return gunzip(data, part.sum) })
		}); err != nil {
			return fail(err)
		}
	}
	s.progressf("pulled FreeBSD's kernel %s (%s)", p, p.Digest)
	return f, nil
}

// gunzip unpacks a file whose SHA-256 has to be sum, in hex.
func gunzip(data []byte, sum string) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(r, maxFreeBSDFile+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxFreeBSDFile {
		return nil, fmt.Errorf("a file of over %d MiB", maxFreeBSDFile>>20)
	}
	if got := sha256.Sum256(out); hex.EncodeToString(got[:]) != sum {
		return nil, fmt.Errorf("a file does not match its checksum %s", sum)
	}
	return out, nil
}
