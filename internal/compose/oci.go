package compose

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/storefile"
)

// What Docker Compose's OCI artifacts are made of, as its publish pushes
// them and its oci:// loader reads them.
const (
	OCIPrefix = "oci://"
	// OCIRemoteEnv turns oci:// off when false, as it does for Docker
	// Compose.
	OCIRemoteEnv = "COMPOSE_EXPERIMENTAL_OCI_REMOTE"

	ArtifactTypeProject   = "application/vnd.docker.compose.project"
	MediaTypeFile         = "application/vnd.docker.compose.file+yaml"
	MediaTypeEnvFile      = "application/vnd.docker.compose.envfile"
	MediaTypeEmptyConfig  = "application/vnd.docker.compose.config.empty.v1+json"
	AnnotationFile        = "com.docker.compose.file"
	AnnotationExtends     = "com.docker.compose.extends"
	AnnotationEnvFile     = "com.docker.compose.envfile"
	AnnotationVersion     = "com.docker.compose.version"
	ociEntryManifestDir   = ".manifest"
	ociEntryManifestFile  = "manifest.json"
	ociMainFile           = "compose.yaml"
	ociTempPrefix         = ".pull-"
	ociStaleEntryPrefix   = ".stale-"
	mediaTypeOCIIndex     = "application/vnd.oci.image.index.v1+json"
	mediaTypeDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeDockerSchema = "application/vnd.docker.distribution.manifest.v2+json"
)

// OCILoader reads the compose files of oci:// references, as Docker
// Compose does: it pulls the artifact a reference names, once a digest,
// into a directory of Cache, and gives compose-go the compose.yaml there.
// A tag is resolved again each time.
type OCILoader struct {
	// Cache is where artifacts are kept, a directory each, named by the
	// hex of their digest.
	Cache string
	// Insecure are the registries, host[:port], reached over plain HTTP,
	// as the --insecure-registry flag names them. Local addresses are
	// anyway.
	Insecure []string
	// Remote are the options of each request: credentials, transport.
	Remote []remote.Option

	mu    sync.Mutex
	known map[string]string
}

var _ loader.ResourceLoader = (*OCILoader)(nil)

func (l *OCILoader) Accept(path string) bool { return strings.HasPrefix(path, OCIPrefix) }

// Dir is the directory the artifact of path was pulled into.
func (l *OCILoader) Dir(path string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.known[path]
}

// Loaded are the oci:// paths read so far, in no order.
func (l *OCILoader) Loaded() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Collect(maps.Keys(l.known))
}

func (l *OCILoader) Load(ctx context.Context, path string) (string, error) {
	if err := ociEnabled(); err != nil {
		return "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	local, ok := l.known[path]
	if !ok {
		var err error
		if local, err = l.pull(ctx, strings.TrimPrefix(path, OCIPrefix)); err != nil {
			return "", err
		}
		if l.known == nil {
			l.known = map[string]string{}
		}
		l.known[path] = local
	}
	return filepath.Join(local, ociMainFile), nil
}

// ociEnabled refuses oci:// when COMPOSE_EXPERIMENTAL_OCI_REMOTE says so.
func ociEnabled() error {
	v := os.Getenv(OCIRemoteEnv)
	if v == "" {
		return nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return fmt.Errorf("%s environment variable expects boolean value: %w", OCIRemoteEnv, err)
	}
	if !on {
		return fmt.Errorf("OCI remote resource is disabled by %q", OCIRemoteEnv)
	}
	return nil
}

// ParseOCIReference reads a reference as Docker Compose does, with its
// errors, and gives it as go-containerregistry takes it, over plain HTTP
// to the insecure registries.
func ParseOCIReference(s string, insecure []string) (reference.Named, name.Reference, error) {
	named, err := reference.ParseDockerRef(s)
	if err != nil {
		return nil, nil, err
	}
	var opts []name.Option
	for _, h := range insecure {
		if h == reference.Domain(named) {
			opts = append(opts, name.Insecure)
		}
	}
	ref, err := name.ParseReference(named.String(), opts...)
	if err != nil {
		return nil, nil, err
	}
	return named, ref, nil
}

// pull resolves ref and pulls its artifact into the cache, unless it is
// there, and returns its directory.
func (l *OCILoader) pull(ctx context.Context, s string) (string, error) {
	named, ref, err := ParseOCIReference(s, l.Insecure)
	if err != nil {
		return "", err
	}
	opts := append([]remote.Option{remote.WithContext(ctx)}, l.Remote...)
	failed := func(err error) error {
		var te *transport.Error
		if errors.As(err, &te) && te.StatusCode == http.StatusNotFound {
			err = fmt.Errorf("%s: not found", named)
		}
		return fmt.Errorf("failed to pull OCI resource %q: %w", named.String(), err)
	}
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return "", failed(err)
	}
	dgst := digest.Digest(desc.Digest.String())
	local := filepath.Join(l.Cache, dgst.Encoded())
	if ociEntryMatches(local, dgst) {
		return local, nil
	}
	root := desc.Manifest
	body := root
	index, err := isIndex(string(desc.MediaType), body)
	if err != nil {
		return "", failed(err)
	}
	if index {
		d, err := composeManifestOf(body)
		if err != nil {
			return "", err
		}
		if d == "" {
			return "", fmt.Errorf("OCI index %s doesn't refer to compose artifacts", named)
		}
		m, err := remote.Get(ref.Context().Digest(d.String()), opts...)
		if err != nil {
			return "", failed(err)
		}
		body = m.Manifest
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return "", err
	}
	if err := os.MkdirAll(l.Cache, 0o700); err != nil {
		return "", fmt.Errorf("initializing remote resource cache: %w", err)
	}
	tmp, err := os.MkdirTemp(l.Cache, ociTempPrefix)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	blob := func(d ocispec.Descriptor) ([]byte, error) {
		if d.Data != nil && digest.FromBytes(d.Data) == d.Digest {
			return d.Data, nil
		}
		layer, err := remote.Layer(ref.Context().Digest(d.Digest.String()), opts...)
		if err != nil {
			return nil, err
		}
		rc, err := layer.Compressed()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		var b bytes.Buffer
		if _, err := b.ReadFrom(rc); err != nil {
			return nil, err
		}
		if digest.FromBytes(b.Bytes()) != d.Digest {
			return nil, fmt.Errorf("blob %s does not have its digest", d.Digest)
		}
		return b.Bytes(), nil
	}
	if err := ExtractArtifact(tmp, named.String(), m, blob); err != nil {
		return "", err
	}
	if fi, err := os.Stat(filepath.Join(tmp, ociMainFile)); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s holds no compose file", named)
	}
	if err := os.Mkdir(filepath.Join(tmp, ociEntryManifestDir), 0o700); err != nil {
		return "", fmt.Errorf("invalid OCI artifact: %w", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ociEntryManifestDir, ociEntryManifestFile), root, 0o600); err != nil {
		return "", err
	}
	if err := moveOCIEntry(l.Cache, tmp, local, dgst); err != nil {
		return "", err
	}
	return local, nil
}

// isIndex tells whether a registry's document is an image index, from
// what it says it is; a media type served with it that says otherwise is
// refused.
func isIndex(served string, body []byte) (bool, error) {
	var doc struct {
		MediaType string          `json:"mediaType"`
		Manifests json.RawMessage `json:"manifests"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return false, fmt.Errorf("invalid manifest: %w", err)
	}
	indexType := func(t string) bool { return t == mediaTypeOCIIndex || t == mediaTypeDockerList }
	index := indexType(doc.MediaType) || doc.MediaType == "" && doc.Manifests != nil
	if (indexType(served) || served == mediaTypeOCIManifest || served == mediaTypeDockerSchema) && indexType(served) != index {
		return false, fmt.Errorf("manifest is reported as %s, which it is not", served)
	}
	return index, nil
}

// composeManifestOf is the digest of the compose artifact an index, as
// publish --app pushes it, refers to, if it refers to one.
func composeManifestOf(index []byte) (digest.Digest, error) {
	var ix ocispec.Index
	if err := json.Unmarshal(index, &ix); err != nil {
		return "", err
	}
	var found digest.Digest
	for _, m := range ix.Manifests {
		if m.ArtifactType == ArtifactTypeProject {
			found = m.Digest // the last, as Docker Compose takes it
		}
	}
	return found, nil
}

// ExtractArtifact writes the files of a compose artifact into dir, as
// Docker Compose does: its compose files one after the other into
// compose.yaml, the files they extend and their env files by the names
// their annotations give. blob reads a layer; ref names the artifact in
// errors.
func ExtractArtifact(dir, ref string, m ocispec.Manifest, blob func(ocispec.Descriptor) ([]byte, error)) error {
	if m.ArtifactType != "" && m.ArtifactType != ArtifactTypeProject ||
		m.ArtifactType == "" && m.Config.MediaType != MediaTypeEmptyConfig {
		return fmt.Errorf("%s is not a compose project OCI artifact, but %s", ref, m.ArtifactType)
	}
	for i, layer := range m.Layers {
		data, err := blob(layer)
		if err != nil {
			return err
		}
		switch layer.MediaType {
		case MediaTypeFile:
			file := ociMainFile
			if _, ok := layer.Annotations[AnnotationExtends]; ok {
				file = layer.Annotations[AnnotationFile]
				if err := checkArtifactName(file); err != nil {
					return err
				}
			}
			f, err := os.OpenFile(filepath.Join(dir, file), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
			if err != nil {
				return err
			}
			// Before each compose file but the first, one it extends
			// too, which yaml takes for an empty document first, as
			// Docker Compose writes them.
			if _, ok := layer.Annotations[AnnotationFile]; ok && i > 0 {
				f.Write([]byte("\n---\n"))
			}
			_, err = f.Write(data)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case MediaTypeEnvFile:
			file, ok := layer.Annotations[AnnotationEnvFile]
			if !ok {
				return fmt.Errorf("missing annotation %s in layer %q", AnnotationEnvFile, layer.Digest)
			}
			if err := checkArtifactName(file); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkArtifactName refuses a file name an artifact gives that is not of
// a file in the artifact's directory.
func checkArtifactName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `\/:`) {
		return errors.New("invalid OCI artifact")
	}
	return nil
}

// ociEntryMatches tells whether dir holds a complete artifact of dgst: one
// with the manifest of that digest.
func ociEntryMatches(dir string, dgst digest.Digest) bool {
	if dgst.Validate() != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, ociEntryManifestDir, ociEntryManifestFile))
	return err == nil && dgst.Algorithm().FromBytes(b) == dgst
}

// moveOCIEntry puts the artifact pulled into tmp in place at local, unless
// another pull has, setting aside what else is there. tmp's files are
// new, which Windows' antivirus may hold for a moment, refusing the rename:
// RenameNew waits that out.
func moveOCIEntry(cache, tmp, local string, dgst digest.Digest) error {
	if err := storefile.RenameNew(tmp, local); err == nil || ociEntryMatches(local, dgst) {
		return nil
	}
	aside, err := os.MkdirTemp(cache, ociStaleEntryPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(aside)
	if err := os.Rename(local, filepath.Join(aside, filepath.Base(local))); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := storefile.RenameNew(tmp, local); err != nil && !ociEntryMatches(local, dgst) {
		return err
	}
	return nil
}

// ArtifactFileName is the name publish gives a file a compose file refers
// to, an env file or one it extends, in the artifact: the hex of the
// SHA-256 of its path, with ext.
func ArtifactFileName(path, ext string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:]) + ext
}
