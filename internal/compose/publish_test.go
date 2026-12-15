package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestReplaceInYAML(t *testing.T) {
	for _, tc := range []struct{ in, out string }{
		{"services:\n  web:\n    extends:\n      file: base.yaml\n      service: b\n", "services:\n  web:\n    extends:\n      file: H\n      service: b\n"},
		// Docker Compose replaces to the end of the line, and breaks this.
		{"services:\n  web:\n    extends: {file: base.yaml, service: b}\n", "services:\n  web:\n    extends: {file: H, service: b}\n"},
		{"services:\n  web:\n    extends: {file: \"b\\\"a.yaml\", service: b} # c\n", "services:\n  web:\n    extends: {file: H, service: b} # c\n"},
		{"services:\n  web:\n    extends: {file: 'it''s.yaml', service: b}\n", "services:\n  web:\n    extends: {file: H, service: b}\n"},
	} {
		got, err := replaceExtendsFile([]byte(tc.in), "web", "H")
		if err != nil || string(got) != tc.out {
			t.Errorf("extends in\n%s: %v\n%s\nwant\n%s", tc.in, err, got, tc.out)
		}
	}
	for _, tc := range []struct {
		in  string
		i   int
		out string
	}{
		{"services:\n  web:\n    env_file: a.env\n", 0, "services:\n  web:\n    env_file: H\n"},
		{"services:\n  web:\n    env_file: [a.env, b.env]\n", 1, "services:\n  web:\n    env_file: [a.env, H]\n"},
		{"services:\n  web:\n    env_file:\n      - path: a.env\n        required: false\n", 0, "services:\n  web:\n    env_file:\n      - path: H\n        required: false\n"},
		{"services:\n  wéb:\n    env_file: [é.env, b.env]\n", 0, "services:\n  wéb:\n    env_file: [H, b.env]\n"},
	} {
		svc := "web"
		if strings.Contains(tc.in, "wéb") {
			svc = "wéb"
		}
		got, err := replaceEnvFile([]byte(tc.in), svc, tc.i, "H")
		if err != nil || string(got) != tc.out {
			t.Errorf("env_file %d in\n%s: %v\n%s\nwant\n%s", tc.i, tc.in, err, got, tc.out)
		}
	}
}

// testProject writes a project with a flow extends, an env file and a
// literal password, and loads it.
func testProject(t *testing.T) (string, LoadOptions) {
	dir := t.TempDir()
	files := map[string]string{
		"compose.yaml": "services:\n  web:\n    image: alpine:3.20\n    env_file: [web.env]\n    extends: {file: base.yaml, service: base}\n" +
			"    environment:\n      PASSWORD: hunter2\n      TOKEN: ${TOKEN}\n      GREETING: \"${GREETING:-hi}\"\n",
		"base.yaml": "services:\n  base:\n    command: [sh, -c, \"echo $$FROM_ENV\"]\n",
		"web.env":   "FROM_ENV=from-env-file\n",
	}
	for f, c := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, LoadOptions{Files: []string{filepath.Join(dir, "compose.yaml")}, Name: "p"}
}

func TestPublishRoundTrip(t *testing.T) {
	dir, lo := testProject(t)
	p, err := Load(context.Background(), lo)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	layers, err := PublishLayers(ctx, p, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	ext, env := ArtifactFileName(filepath.Join(dir, "base.yaml"), ".yaml"), ArtifactFileName(filepath.Join(dir, "web.env"), ".env")
	var kinds []string
	for _, l := range layers {
		kinds = append(kinds, l.MediaType+" "+l.Annotations[AnnotationFile]+l.Annotations[AnnotationEnvFile]+" "+l.Annotations[AnnotationExtends])
		if l.Annotations[AnnotationVersion] != Version() || l.Digest != digest.FromBytes(l.Data) {
			t.Errorf("layer %v", l)
		}
	}
	want := []string{MediaTypeFile + " compose.yaml ", MediaTypeFile + " " + ext + " true", MediaTypeEnvFile + " " + env + " "}
	if strings.Join(kinds, "\n") != strings.Join(want, "\n") {
		t.Fatalf("layers:\n%s\nwant\n%s", strings.Join(kinds, "\n"), strings.Join(want, "\n"))
	}
	if main := string(layers[0].Data); strings.Contains(main, dir) || !strings.Contains(main, "extends: {file: "+ext+", service: base}") {
		t.Errorf("compose.yaml as published:\n%s", main)
	}

	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	tag, _ := name.ParseReference(host + "/p/app:1")
	desc, fellBack, err := PushArtifact(tag, layers, "")
	if err != nil || fellBack || desc.ArtifactType != ArtifactTypeProject {
		t.Fatalf("push: %v, fell back %v, %+v", err, fellBack, desc)
	}
	oci := &OCILoader{Cache: t.TempDir()}
	back, err := Load(ctx, LoadOptions{Files: []string{OCIPrefix + host + "/p/app:1"}, Name: "q", OCI: oci})
	if err != nil {
		t.Fatal(err)
	}
	web := back.Services["web"]
	if web.Environment["FROM_ENV"] == nil || *web.Environment["FROM_ENV"] != "from-env-file" || *web.Environment["GREETING"] != "hi" ||
		strings.Join(web.Command, " ") != "sh -c echo $FROM_ENV" || back.WorkingDir != oci.Dir(OCIPrefix+host+"/p/app:1") {
		t.Errorf("read back: %+v in %s", web, back.WorkingDir)
	}

	// --app: the images copied, in an index whose subject is the artifact.
	img, _ := random.Image(64, 1)
	src, _ := name.ParseReference(host + "/lib/img:1")
	if err := remote.Write(src, img); err != nil {
		t.Fatal(err)
	}
	if err := PushAppIndex(tag.Context(), desc, []string{host + "/lib/img:1"}, nil); err != nil {
		t.Fatal(err)
	}
	imgDigest, _ := img.Digest()
	if _, err := remote.Head(tag.Context().Digest(imgDigest.String())); err != nil {
		t.Errorf("image not copied: %v", err)
	}

	digests, err := ImageDigests(p, func(reference.Named) (digest.Digest, error) { return digest.FromString("x"), nil })
	if err != nil || string(digests) != "services:\n  web:\n    image: docker.io/library/alpine:3.20@"+digest.FromString("x").String()+"\n" {
		t.Errorf("image digests: %v\n%s", err, digests)
	}
}

// A registry that refuses OCI 1.1 manifests gets 1.0's.
func TestPushArtifactFallback(t *testing.T) {
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte(`"artifactType"`)) {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"errors":[{"code":"MANIFEST_INVALID","message":"no"}]}`)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		reg.ServeHTTP(w, r)
	}))
	defer srv.Close()
	tag, _ := name.ParseReference(strings.TrimPrefix(srv.URL, "http://") + "/p/app:1")
	layer := artifactLayer(MediaTypeFile, AnnotationFile, "compose.yaml", []byte("services: {}\n"))
	if _, fellBack, err := PushArtifact(tag, []ocispec.Descriptor{layer}, ""); err != nil || !fellBack {
		t.Fatalf("auto: %v, fell back %v", err, fellBack)
	}
	d, err := remote.Get(tag)
	if err != nil {
		t.Fatal(err)
	}
	var m ocispec.Manifest
	json.Unmarshal(d.Manifest, &m)
	if m.ArtifactType != "" || m.Config.MediaType != MediaTypeEmptyConfig {
		t.Errorf("1.0 manifest: %s", d.Manifest)
	}
	if _, _, err := PushArtifact(tag, []ocispec.Descriptor{layer}, OCIVersion11); err == nil {
		t.Error("1.1 asked for, and refused: no error")
	}
}

func TestArtifactManifest(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	layer := artifactLayer(MediaTypeFile, AnnotationFile, "compose.yaml", []byte("x"))
	b, _, err := ArtifactManifest([]ocispec.Descriptor{layer}, OCIVersion11, now)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","artifactType":"application/vnd.docker.compose.project",` +
		`"config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2,"data":"e30="},"layers":[`
	if !strings.HasPrefix(string(b), want) || !strings.HasSuffix(string(b), `"annotations":{"org.opencontainers.image.created":"2026-12-15T10:00:00Z"}}`) {
		t.Errorf("1.1:\n%s", b)
	}
	if _, _, err := ArtifactManifest(nil, "2.0", now); err == nil || err.Error() != "unsupported OCI version: 2.0" {
		t.Errorf("2.0: %v", err)
	}
}

func TestPublishPrompts(t *testing.T) {
	_, lo := testProject(t)
	p, err := Load(context.Background(), lo)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := EnvPrompts(context.Background(), p, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "you are about to publish env-related declarations within your OCI artifact.\n" +
		"env_file paths and literal values for sensitive-looking keys are embedded as-is in the published YAML;\n" +
		"interpolated values like \"${VAR}\" are kept symbolic and have already been excluded.\n" +
		"  \"web\": env_file declared\n  \"web\": literal value for \"PASSWORD\"\n" +
		"Use --with-env to silence this prompt and always publish env declarations.\nAre you ok to publish these env declarations?"
	if len(prompts) != 1 || prompts[0] != want {
		t.Errorf("env prompts: %q", prompts)
	}
	if prompts, _ := EnvPrompts(context.Background(), p, true); len(prompts) != 0 {
		t.Errorf("--with-env: %q", prompts)
	}
	if q := BindMountsPrompt(p); q != "" {
		t.Errorf("no bind mounts: %q", q)
	}
	for _, tc := range []struct {
		k, v string
		want bool
	}{
		{"PASSWORD", "hunter2", true}, {"DB_PASS", "x1y2z3", true}, {"api-key", "abc", true},
		{"PASSWORD", "${PW}", false}, {"PASSWORD", "$PW", false}, {"PASSWORD", "ab", false}, {"HOME", "/root", false},
		{"PASSWORD", "$$literal", true},
	} {
		if got := sensitive(tc.k, tc.v); got != tc.want {
			t.Errorf("sensitive(%q, %q) = %v", tc.k, tc.v, got)
		}
	}
}
