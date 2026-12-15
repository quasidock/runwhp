package compose

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// testRaw is a manifest or an index to put as it is.
type testRaw struct {
	b  []byte
	mt string
}

func (r testRaw) RawManifest() ([]byte, error)        { return r.b, nil }
func (r testRaw) MediaType() (types.MediaType, error) { return types.MediaType(r.mt), nil }

func testLayer(mt string, data []byte, annotations map[string]string) ocispec.Descriptor {
	return ocispec.Descriptor{MediaType: mt, Digest: digest.FromBytes(data), Size: int64(len(data)), Data: data, Annotations: annotations}
}

// testArtifact is an artifact as Docker Compose's publish makes it, 1.1's
// or 1.0's.
func testArtifact(v11 bool, layers ...ocispec.Descriptor) ocispec.Manifest {
	m := ocispec.Manifest{MediaType: ocispec.MediaTypeImageManifest, Layers: layers,
		Annotations: map[string]string{"org.opencontainers.image.created": "2026-12-15T10:00:00Z"}}
	m.SchemaVersion = 2
	if v11 {
		m.ArtifactType = ArtifactTypeProject
		m.Config = ocispec.DescriptorEmptyJSON
	} else {
		m.Config = ocispec.Descriptor{MediaType: MediaTypeEmptyConfig, Digest: digest.FromBytes([]byte("{}")), Size: 2}
	}
	return m
}

func TestExtractArtifact(t *testing.T) {
	ext := ArtifactFileName(`C:\p\base.yaml`, ".yaml")
	env := ArtifactFileName(`C:\p\web.env`, ".env")
	m := testArtifact(true,
		testLayer(MediaTypeFile, []byte("services:\n  web:\n    image: a\n"), map[string]string{AnnotationFile: "compose.yaml"}),
		testLayer(MediaTypeFile, []byte("services:\n  web:\n    image: b\n"), map[string]string{AnnotationFile: "override.yaml"}),
		testLayer(MediaTypeFile, []byte("services:\n  base: {}\n"), map[string]string{AnnotationFile: ext, AnnotationExtends: "true"}),
		testLayer(MediaTypeEnvFile, []byte("A=1\n"), map[string]string{AnnotationEnvFile: env}),
	)
	blob := func(d ocispec.Descriptor) ([]byte, error) { return d.Data, nil }
	dir := t.TempDir()
	if err := ExtractArtifact(dir, "r", m, blob); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"compose.yaml": "services:\n  web:\n    image: a\n\n---\nservices:\n  web:\n    image: b\n",
		// As Docker Compose writes it: a document separator before each
		// compose file layer but the first, a file of its own or not.
		ext: "\n---\nservices:\n  base: {}\n",
		env: "A=1\n",
	} {
		if got, _ := os.ReadFile(filepath.Join(dir, file)); string(got) != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}

	if err := ExtractArtifact(t.TempDir(), "r", testArtifact(false, m.Layers[0]), blob); err != nil {
		t.Errorf("OCI 1.0: %v", err)
	}
	image := ocispec.Manifest{Config: ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig}}
	if err := ExtractArtifact(t.TempDir(), "r", image, blob); err == nil || err.Error() != "r is not a compose project OCI artifact, but " {
		t.Errorf("an image: %v", err)
	}
	for _, bad := range []string{"../x.env", `a\b.env`, "c:x.env", ".."} {
		m := testArtifact(true, testLayer(MediaTypeEnvFile, []byte("A=1"), map[string]string{AnnotationEnvFile: bad}))
		if err := ExtractArtifact(t.TempDir(), "r", m, blob); err == nil || err.Error() != "invalid OCI artifact" {
			t.Errorf("env file %q: %v", bad, err)
		}
	}
}

func TestOCILoader(t *testing.T) {
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	put := func(t *testing.T, ref string, m any, mt string) digest.Digest {
		t.Helper()
		b, _ := json.Marshal(m)
		r, err := name.ParseReference(ref)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Put(r, testRaw{b, mt}); err != nil {
			t.Fatal(err)
		}
		return digest.FromBytes(b)
	}
	pushBlobs := func(t *testing.T, repo string, ds ...ocispec.Descriptor) {
		t.Helper()
		r, _ := name.NewRepository(repo)
		for _, d := range ds {
			if err := remote.WriteLayer(r, static.NewLayer(d.Data, types.MediaType(d.MediaType))); err != nil {
				t.Fatal(err)
			}
		}
	}
	main := testLayer(MediaTypeFile, []byte("services:\n  web:\n    image: alpine\n"), map[string]string{AnnotationFile: "compose.yaml"})
	empty := ocispec.DescriptorEmptyJSON
	empty.Data = []byte("{}")
	pushBlobs(t, host+"/p/app", main, empty)
	m := testArtifact(true, main)
	dgst := put(t, host+"/p/app:1", m, ocispec.MediaTypeImageManifest)

	cache := t.TempDir()
	l := &OCILoader{Cache: cache}
	path := OCIPrefix + host + "/p/app:1"
	if !l.Accept(path) || l.Accept("compose.yaml") {
		t.Fatal("Accept")
	}
	got, err := l.Load(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cache, dgst.Encoded(), "compose.yaml"); got != want || l.Dir(path) != filepath.Dir(want) {
		t.Fatalf("Load: %s, Dir %s; want %s", got, l.Dir(path), want)
	}
	if b, _ := os.ReadFile(got); string(b) != string(main.Data) {
		t.Errorf("compose.yaml: %q", b)
	}
	// Pulled once a digest: another loader finds it in the cache.
	os.WriteFile(filepath.Join(filepath.Dir(got), "marker"), nil, 0o600)
	if _, err := (&OCILoader{Cache: cache}).Load(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(got), "marker")); err != nil {
		t.Error("pulled again")
	}

	// An index, as publish --app pushes it, refers to the artifact.
	other := put(t, host+"/p/app:other", testArtifact(false, main), ocispec.MediaTypeImageManifest)
	ix := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{
		{MediaType: ocispec.MediaTypeImageManifest, Digest: other, Size: 1},
		{MediaType: ocispec.MediaTypeImageManifest, ArtifactType: ArtifactTypeProject, Digest: dgst, Size: 1},
	}}
	ix.SchemaVersion = 2
	put(t, host+"/p/app:app", ix, ocispec.MediaTypeImageIndex)
	if got, err := (&OCILoader{Cache: t.TempDir()}).Load(context.Background(), OCIPrefix+host+"/p/app:app"); err != nil {
		t.Errorf("index: %v", err)
	} else if b, _ := os.ReadFile(got); string(b) != string(main.Data) {
		t.Errorf("index: compose.yaml %q", b)
	}

	for _, tc := range []struct{ ref, want string }{
		{host + "/p/app:nosuch", `failed to pull OCI resource "` + host + `/p/app:nosuch": ` + host + `/p/app:nosuch: not found`},
		{host + "/P/app", "invalid reference format: repository name (P/app) must be lowercase"},
	} {
		if _, err := (&OCILoader{Cache: t.TempDir()}).Load(context.Background(), OCIPrefix+tc.ref); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v\nwant %s", tc.ref, err, tc.want)
		}
	}
	t.Setenv(OCIRemoteEnv, "0")
	if _, err := (&OCILoader{Cache: t.TempDir()}).Load(context.Background(), path); err == nil || err.Error() != `OCI remote resource is disabled by "COMPOSE_EXPERIMENTAL_OCI_REMOTE"` {
		t.Errorf("disabled: %v", err)
	}
}
