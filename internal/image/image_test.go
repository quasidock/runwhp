package image

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Microsoft/hcsshim/ext4/tar2ext4"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/platform"
)

type entry struct {
	name, body string
	dir        bool
}

func tarLayer(t *testing.T, entries ...entry) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.dir {
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, e.body)
	}
	tw.Close()
	data := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// testRegistry serves an in-process registry and counts requests.
func testRegistry(t *testing.T) (host string, requests *atomic.Int64) {
	requests = &atomic.Int64{}
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	// go-containerregistry speaks plain HTTP to localhost.
	return strings.Replace(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1", "localhost", 1), requests
}

func push(t *testing.T, ref string, arch string, layers ...v1.Layer) v1.Image {
	t.Helper()
	img, err := mutate.AppendLayers(empty.Image, layers...)
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture = "linux", arch
	cf.Config.Entrypoint = []string{"/bin/sh"}
	if img, err = mutate.ConfigFile(img, cf); err != nil {
		t.Fatal(err)
	}
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	return img
}

func TestPullAndCache(t *testing.T) {
	host, requests := testRegistry(t)
	ref := host + "/test/app:1"
	base := tarLayer(t, entry{name: "etc/", dir: true}, entry{name: "etc/os-release", body: "NAME=test\n"})
	top := tarLayer(t, entry{name: "etc/.wh.os-release"}, entry{name: "data/", dir: true}, entry{name: "data/.wh..wh..opq"})
	pushed := push(t, ref, "amd64", base, top, tarLayer(t))

	s := Open(t.TempDir())
	var progress bytes.Buffer
	s.Progress = &progress
	ctx := context.Background()

	if _, err := s.Ensure(ctx, ref, PullNever); err == nil {
		t.Fatal("--pull=never succeeded with an empty store")
	}
	img, err := s.Ensure(ctx, ref, PullMissing)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := pushed.Digest(); img.Digest != d.String() || img.Ref != ref {
		t.Errorf("record %+v, want digest %s", img, d)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	if len(layers) != 2 {
		t.Fatalf("layers = %v; the empty third layer should be skipped", layers)
	}
	for _, d := range layers {
		p, _ := s.Layers.Path(d)
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tar2ext4.ReadExt4SuperBlockReadSeeker(f); err != nil {
			t.Errorf("layer %s is not ext4: %v", d, err)
		}
		f.Close()
	}
	// The pull kept what save needs: each layer's tar metadata, and the
	// configuration blob as the registry served it.
	for _, d := range layers {
		if !s.Layers.HasSplit(d) {
			t.Errorf("layer %s has no tar metadata", d)
		}
	}
	raw, _ := pushed.RawConfigFile()
	if blob, err := s.RawConfig(img); err != nil || !bytes.Equal(blob, raw) {
		t.Errorf("configuration blob: %v; equal %v", err, bytes.Equal(blob, raw))
	}
	if !strings.Contains(progress.String(), "converting to ext4") {
		t.Errorf("no progress reported: %q", progress.String())
	}

	// A second Ensure is served from the store without the registry.
	before := requests.Load()
	if _, err := s.Ensure(ctx, ref, PullMissing); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != before {
		t.Error("--pull=missing contacted the registry for a cached image")
	}
	if _, err := s.Ensure(ctx, ref, PullNever); err != nil {
		t.Error(err)
	}
	if _, err := s.Ensure(ctx, ref, PullAlways); err != nil || requests.Load() == before {
		t.Errorf("--pull=always did not contact the registry (err %v)", err)
	}

	// Losing a layer file makes the image absent again.
	p, _ := s.Layers.Path(layers[0])
	os.Remove(p)
	if _, err := s.Get(ref); !errors.Is(err, ErrNotPresent) {
		t.Errorf("Get with a missing layer: %v", err)
	}
}

// pushIndex pushes an index of one image for each platform, given as
// os/arch[/variant], each with a layer naming it, and returns the images.
func pushIndex(t *testing.T, ref string, plats ...string) map[string]v1.Image {
	t.Helper()
	idx := v1.ImageIndex(empty.Index)
	imgs := map[string]v1.Image{}
	for _, p := range plats {
		parts := strings.Split(p, "/")
		img, err := mutate.AppendLayers(empty.Image, tarLayer(t, entry{name: "platform", body: p}))
		if err != nil {
			t.Fatal(err)
		}
		cf, _ := img.ConfigFile()
		cf = cf.DeepCopy()
		cf.OS, cf.Architecture = parts[0], parts[1]
		if len(parts) > 2 {
			cf.Variant = parts[2]
		}
		if img, err = mutate.ConfigFile(img, cf); err != nil {
			t.Fatal(err)
		}
		vp := &v1.Platform{OS: cf.OS, Architecture: cf.Architecture, Variant: cf.Variant}
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: vp}})
		imgs[p] = img
	}
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(r, idx); err != nil {
		t.Fatal(err)
	}
	return imgs
}

func TestPullPlatform(t *testing.T) {
	host, _ := testRegistry(t)
	ctx := context.Background()
	ref := host + "/test/multi:1"
	imgs := pushIndex(t, ref, "linux/amd64", "linux/arm64/v8", "linux/arm/v7", "linux/386", "windows/amd64")
	s := Open(t.TempDir())
	for _, c := range []struct{ want, got string }{
		{"", "linux/amd64"},
		{"linux/arm64", "linux/arm64/v8"},
		{"linux/arm64/v8", "linux/arm64/v8"},
		{"linux/arm", "linux/arm/v7"},
		{"linux/arm/v7", "linux/arm/v7"},
		{"linux/386", "linux/386"},
		{"linux/amd64", "linux/amd64"},
	} {
		var want *ocispec.Platform
		if c.want != "" {
			p, err := platform.Parse(c.want)
			if err != nil {
				t.Fatal(err)
			}
			want = &p
		}
		img, err := s.PullPlatform(ctx, ref, want)
		if err != nil {
			t.Errorf("pull for %q: %v", c.want, err)
			continue
		}
		d, _ := imgs[c.got].Digest()
		if img.Digest != d.String() {
			t.Errorf("pull for %q: got %s, want %s's", c.want, platform.Format(img.Platform()), c.got)
		}
		if got, _ := s.Get(ref); got == nil || got.Digest != d.String() {
			t.Errorf("pull for %q did not move the tag", c.want)
		}
	}

	// A platform the index lacks, in Docker's words.
	s390x, _ := platform.Parse("linux/s390x")
	_, err := s.PullPlatform(ctx, ref, &s390x)
	var nm *NoMatchError
	if !errors.As(err, &nm) || err.Error() != "no matching manifest for linux/s390x in the manifest list entries" {
		t.Errorf("pull of a missing platform: %v", err)
	}
	arm6, _ := platform.Parse("linux/arm/v6")
	if _, err := s.PullPlatform(ctx, ref, &arm6); !errors.As(err, &nm) {
		t.Errorf("arm/v7 served arm/v6: %v", err)
	}
	// An index without the host's.
	armOnly := host + "/test/armonly:1"
	pushIndex(t, armOnly, "linux/arm64/v8")
	if _, err := s.Pull(ctx, armOnly); err == nil || err.Error() != "no matching manifest for linux/amd64 in the manifest list entries" {
		t.Errorf("pull of an index without amd64: %v", err)
	}
	// One image of another platform is pulled, as Docker pulls it.
	single := host + "/test/arm:1"
	push(t, single, "arm64", tarLayer(t, entry{name: "a", body: "x"}))
	img, err := s.Pull(ctx, single)
	if err != nil || img.Platform().Architecture != "arm64" {
		t.Errorf("pull of one arm64 image: %v", err)
	}
	// A Windows image is not.
	win := host + "/test/win:1"
	pushIndex(t, win, "windows/amd64")
	winP, _ := platform.Parse("windows/amd64")
	if _, err := s.PullPlatform(ctx, win, &winP); err == nil || !strings.Contains(err.Error(), "cannot be used on this platform") {
		t.Errorf("pull of a windows image: %v", err)
	}
}

func TestEnsurePlatform(t *testing.T) {
	host, requests := testRegistry(t)
	ctx := context.Background()
	ref := host + "/test/multi:1"
	imgs := pushIndex(t, ref, "linux/amd64", "linux/arm64/v8")
	s := Open(t.TempDir())
	arm64, _ := platform.Parse("linux/arm64")
	amd64, _ := platform.Parse("linux/amd64")

	img, err := s.EnsurePlatform(ctx, ref, PullMissing, &arm64)
	if err != nil || img.Platform().Architecture != "arm64" {
		t.Fatalf("ensure arm64: %v", err)
	}
	// The record serves arm64 again, and any platform without one.
	before := requests.Load()
	if _, err := s.EnsurePlatform(ctx, ref, PullMissing, &arm64); err != nil || requests.Load() != before {
		t.Errorf("ensure arm64 again pulled (err %v)", err)
	}
	if img, err := s.Ensure(ctx, ref, PullMissing); err != nil || img.Platform().Architecture != "arm64" || requests.Load() != before {
		t.Errorf("ensure without a platform: %v", err)
	}
	// Never fails with Docker's text, and is ErrNotPresent, as the API's 404.
	_, err = s.EnsurePlatform(ctx, ref, PullNever, &amd64)
	var pe *PlatformError
	if !errors.As(err, &pe) || !errors.Is(err, ErrNotPresent) ||
		err.Error() != "image with reference "+ref+" was found but its platform (linux/arm64/v8) does not match the specified platform (linux/amd64)" {
		t.Errorf("ensure amd64 under never: %v", err)
	}
	// Missing pulls the platform asked for.
	img, err = s.EnsurePlatform(ctx, ref, PullMissing, &amd64)
	d, _ := imgs["linux/amd64"].Digest()
	if err != nil || img.Digest != d.String() {
		t.Errorf("ensure amd64: %v", err)
	}
	// One image of another platform is pulled, then refused.
	single := host + "/test/arm:1"
	push(t, single, "arm64", tarLayer(t, entry{name: "a", body: "x"}))
	if _, err := s.EnsurePlatform(ctx, single, PullMissing, &amd64); !errors.As(err, &pe) {
		t.Errorf("ensure amd64 of an arm64 image: %v", err)
	}
	if img, err := s.Get(single); err != nil || img.Platform().Architecture != "arm64" {
		t.Errorf("the arm64 image was not kept: %v", err)
	}
}

// TestResolveBase resolves an image without its layers, and completes it
// once its tag has moved: it is the image resolved. One in the store has
// nothing to complete.
func TestResolveBase(t *testing.T) {
	host, _ := testRegistry(t)
	ref := host + "/test/lazy:1"
	pushed := push(t, ref, "amd64", tarLayer(t, entry{name: "a", body: "one"}))
	want, _ := pushed.Digest()
	raw, _ := pushed.RawConfigFile()
	s := Open(t.TempDir())
	ctx := context.Background()
	img, p, err := s.ResolveBase(ctx, ref, PullMissing, platform.Default)
	if err != nil || p == nil {
		t.Fatalf("pending %v: %v", p, err)
	}
	if img.Digest != want.String() || !bytes.Equal(img.Config, raw) {
		t.Errorf("resolved %s, want %s", img.Digest, want)
	}
	layers, _ := img.Layers()
	if s.Layers.Has(layers[0]) {
		t.Error("the layer is in the store before Complete")
	}
	if _, err := s.Get(ref); !errors.Is(err, ErrNotPresent) {
		t.Errorf("recorded before Complete: %v", err)
	}
	push(t, ref, "amd64", tarLayer(t, entry{name: "a", body: "two"}))
	if err := p.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ref)
	if err != nil || got.Digest != want.String() || !s.Layers.Has(layers[0]) {
		t.Errorf("completed: %+v, %v", got, err)
	}
	if blob, err := s.RawConfig(got); err != nil || !bytes.Equal(blob, raw) {
		t.Errorf("the configuration's blob: %v", err)
	}
	if img, p, err := s.ResolveBase(ctx, ref, PullMissing, platform.Default); err != nil || p != nil || img.Digest != want.String() {
		t.Errorf("one in the store: pending %v, %v", p, err)
	}
	if _, _, err := s.ResolveBase(ctx, host+"/test/none:1", PullNever, platform.Default); !errors.Is(err, ErrNotPresent) {
		t.Errorf("--pull=never: %v", err)
	}
}

// TestEnsureBase takes bases of another platform than the tag's into base
// records, leaving the tag as it is.
func TestEnsureBase(t *testing.T) {
	host, requests := testRegistry(t)
	ctx := context.Background()
	ref := host + "/test/multi:1"
	imgs := pushIndex(t, ref, "linux/amd64", "linux/arm64/v8")
	s := Open(t.TempDir())
	arm64, _ := platform.Parse("linux/arm64")
	amd64 := platform.Default
	digest := func(p string) string { d, _ := imgs[p].Digest(); return d.String() }

	// Another platform's, with no tag: a base record, and no tag.
	img, err := s.EnsureBase(ctx, ref, PullMissing, arm64)
	if err != nil || img.Digest != digest("linux/arm64/v8") {
		t.Fatalf("arm64 base: %v", err)
	}
	if _, err := s.Get(ref); !errors.Is(err, ErrNotPresent) {
		t.Errorf("an arm64 base made a tag: %v", err)
	}
	if bs, _ := s.Bases(); len(bs) != 1 || !bs[0].Complete {
		t.Errorf("bases: %v", bs)
	}
	if recs, _ := s.List(); len(recs) != 0 {
		t.Errorf("List lists bases: %v", recs)
	}
	before := requests.Load()
	if img, err := s.EnsureBase(ctx, ref, PullMissing, arm64); err != nil || img.Digest != digest("linux/arm64/v8") || requests.Load() != before {
		t.Errorf("arm64 base again: %v", err)
	}
	// The host's, with no tag: pulled into the tag, as builds always have.
	if img, err := s.EnsureBase(ctx, ref, PullMissing, amd64); err != nil || img.Digest != digest("linux/amd64") {
		t.Errorf("amd64 base: %v", err)
	}
	if img, err := s.Get(ref); err != nil || img.Digest != digest("linux/amd64") {
		t.Errorf("the amd64 base's tag: %v", err)
	}
	// The tag of arm64: an amd64 build's base is a record of its own, and
	// an arm64 build's is the tag's.
	if _, err := s.PullPlatform(ctx, ref, &arm64); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(s.Root, "bases"))
	if img, err := s.EnsureBase(ctx, ref, PullMissing, amd64); err != nil || img.Digest != digest("linux/amd64") {
		t.Errorf("amd64 base, the tag arm64: %v", err)
	}
	if img, _ := s.Get(ref); img == nil || img.Digest != digest("linux/arm64/v8") {
		t.Error("an amd64 base moved the arm64 tag")
	}
	if img, err := s.EnsureBase(ctx, ref, PullNever, arm64); err != nil || img.Digest != digest("linux/arm64/v8") {
		t.Errorf("arm64 base from the tag: %v", err)
	}
	// Never, with no base record of the platform.
	riscv, _ := platform.Parse("linux/riscv64")
	var pe *PlatformError
	if _, err := s.EnsureBase(ctx, ref, PullNever, riscv); !errors.As(err, &pe) {
		t.Errorf("riscv64 base, never: %v", err)
	}
	if _, err := s.EnsureBase(ctx, ref, PullMissing, riscv); err == nil || !strings.Contains(err.Error(), "no matching manifest for linux/riscv64") {
		t.Errorf("riscv64 base: %v", err)
	}
}

func TestLayerDigestMismatch(t *testing.T) {
	s := Open(t.TempDir())
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "f", Mode: 0o644, Size: 1})
	tw.Write([]byte("x"))
	tw.Close()
	wrong := "sha256:" + strings.Repeat("ab", 32)
	if _, err := s.Layers.Put(wrong, &buf); err == nil {
		t.Fatal("stored a layer whose digest does not match")
	}
	if s.Layers.Has(wrong) {
		t.Error("mismatched layer left in the store")
	}
	if _, err := s.Layers.Put("md5:abc", &buf); err == nil {
		t.Error("accepted a non-sha256 digest")
	}
}

func TestBuildProcess(t *testing.T) {
	cfg := v1.Config{
		Entrypoint: []string{"/entry"},
		Cmd:        []string{"default"},
		Env:        []string{"PATH=/bin", "A=1"},
		WorkingDir: "/app",
		User:       "app",
	}
	lookup := func(k string) (string, bool) {
		if k == "HOSTVAR" {
			return "fromhost", true
		}
		return "", false
	}
	for _, tc := range []struct {
		name string
		o    Overrides
		want Process
	}{
		{"image defaults", Overrides{},
			Process{[]string{"/entry", "default"}, cfg.Env, "/app", "app", []string{"/entry"}, []string{"default"}}},
		{"command replaces cmd", Overrides{Cmd: []string{"x", "y"}},
			Process{[]string{"/entry", "x", "y"}, cfg.Env, "/app", "app", []string{"/entry"}, []string{"x", "y"}}},
		{"entrypoint drops cmd", Overrides{Entrypoint: []string{"/other"}, EntrypointSet: true},
			Process{[]string{"/other"}, cfg.Env, "/app", "app", []string{"/other"}, nil}},
		{"entrypoint list", Overrides{Entrypoint: []string{"/bin/sh", "-c"}, EntrypointSet: true, Cmd: []string{"echo hi"}},
			Process{[]string{"/bin/sh", "-c", "echo hi"}, cfg.Env, "/app", "app", []string{"/bin/sh", "-c"}, []string{"echo hi"}}},
		{"empty entrypoint", Overrides{EntrypointSet: true, Cmd: []string{"sh"}},
			Process{[]string{"sh"}, cfg.Env, "/app", "app", nil, []string{"sh"}}},
		{"env, workdir, user", Overrides{Env: []string{"A=2", "B=3", "HOSTVAR", "UNSET"}, Workdir: "/tmp", User: "0:0", LookupEnv: lookup},
			Process{[]string{"/entry", "default"}, []string{"PATH=/bin", "A=2", "B=3", "HOSTVAR=fromhost"}, "/tmp", "0:0", []string{"/entry"}, []string{"default"}}},
	} {
		got, err := BuildProcess(cfg, tc.o)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
	}
	if _, err := BuildProcess(v1.Config{}, Overrides{}); !errors.Is(err, ErrNoCommand) {
		t.Errorf("no command: %v", err)
	}
	if p, _ := BuildProcess(v1.Config{Cmd: []string{"sh"}}, Overrides{}); p.Cwd != "/" {
		t.Errorf("default cwd = %q", p.Cwd)
	}
}

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "get" {
		server, _ := io.ReadAll(os.Stdin)
		switch strings.TrimSpace(string(server)) {
		case authn.DefaultAuthKey:
			io.WriteString(os.Stdout, `{"Username":"hubuser","Secret":"hubpass"}`)
			os.Exit(0)
		case "helper.example.io":
			io.WriteString(os.Stdout, `{"Username":"<token>","Secret":"idtok"}`)
			os.Exit(0)
		}
		io.WriteString(os.Stdout, "credentials not found in native keychain\n")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestPullWithMissingCredentialHelper(t *testing.T) {
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	var requireAuth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requireAuth.Load() {
			u, p, ok := r.BasicAuth()
			if !ok || u != "alice" || p != "secret" {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	host := strings.Replace(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1", "localhost", 1)
	ref := host + "/test/cred:1"
	push(t, ref, "amd64", tarLayer(t, entry{name: "a", body: "x"}))

	cfgDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", cfgDir)
	t.Setenv("PATH", t.TempDir())

	// A missing credsStore binary (such as docker-credential-wincred on a
	// machine without Docker) must not break anonymous pulls.
	writeDockerConfig(t, cfgDir, `{"credsStore":"wincred"}`)
	if _, err := Open(t.TempDir()).Pull(context.Background(), ref); err != nil {
		t.Fatalf("anonymous pull with missing credsStore failed: %v", err)
	}

	// When the helper is absent or has no entry, inline auths in config.json
	// still authenticate the pull.
	requireAuth.Store(true)
	auth := base64.StdEncoding.EncodeToString([]byte("alice:secret"))
	writeDockerConfig(t, cfgDir, fmt.Sprintf(`{"credsStore":"wincred","auths":{%q:{"auth":%q}}}`, host, auth))
	if _, err := Open(t.TempDir()).Pull(context.Background(), ref); err != nil {
		t.Fatalf("authenticated pull with missing credsStore failed: %v", err)
	}
}

func TestKeychain(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", cfgDir)
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	helperPath := filepath.Join(binDir, "docker-credential-testwhp")
	if runtime.GOOS == "windows" {
		helperPath += ".exe"
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, data, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	b64 := func(u, p string) string {
		return base64.StdEncoding.EncodeToString([]byte(u + ":" + p))
	}
	resolve := func(t *testing.T, ref string) (authn.Authenticator, *authn.AuthConfig) {
		t.Helper()
		r, err := name.ParseReference(ref)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := Keychain.Resolve(r.Context())
		if err != nil {
			t.Fatalf("Resolve(%s): %v", ref, err)
		}
		ac, err := auth.Authorization()
		if err != nil {
			t.Fatalf("Authorization(%s): %v", ref, err)
		}
		return auth, ac
	}

	// No config.json -> anonymous.
	if auth, _ := resolve(t, "alpine:3.20"); auth != authn.Anonymous {
		t.Errorf("without config.json: got %v, want Anonymous", auth)
	}

	// Working credsStore and credHelpers, plus fallback to inline auths when
	// the helper has no credentials for a registry.
	writeDockerConfig(t, cfgDir, fmt.Sprintf(`{
		"credsStore": "testwhp",
		"credHelpers": {
			"https://helper.example.io/v2/": "testwhp",
			"missing.example.io": "no-such-helper"
		},
		"auths": {
			"test.io/repo-a": {"auth": %q},
			"http://test.io/v2/": {"auth": %q},
			"missing.example.io": {"auth": %q}
		}
	}`, b64("repo-user", "repo-pass"), b64("reg-user", "reg-pass"), b64("fb-user", "fb-pass")))

	if _, ac := resolve(t, "alpine:3.20"); ac.Username != "hubuser" || ac.Password != "hubpass" {
		t.Errorf("Docker Hub from credsStore: got %+v", ac)
	}
	if _, ac := resolve(t, "helper.example.io/app:1"); ac.Username != "<token>" || ac.IdentityToken != "idtok" {
		t.Errorf("credHelpers identity token: got %+v", ac)
	}
	if _, ac := resolve(t, "missing.example.io/app:1"); ac.Username != "fb-user" || ac.Password != "fb-pass" {
		t.Errorf("fallback when credHelper binary is missing: got %+v", ac)
	}
	if _, ac := resolve(t, "test.io/repo-a:1"); ac.Username != "repo-user" || ac.Password != "repo-pass" {
		t.Errorf("repo-specific auth: got %+v", ac)
	}
	if _, ac := resolve(t, "test.io/repo-b:1"); ac.Username != "reg-user" || ac.Password != "reg-pass" {
		t.Errorf("registry URL auth fallback: got %+v", ac)
	}
	if auth, _ := resolve(t, "unknown.example.io/app:1"); auth != authn.Anonymous {
		t.Errorf("unconfigured registry: got %v, want Anonymous", auth)
	}
}

func writeDockerConfig(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckSystem(t *testing.T) {
	for _, c := range []struct{ os, arch, want string }{
		{"linux", "amd64", ""},
		{"linux", "riscv64", ""}, // an emulator's
		{"", "", ""},             // an old image that does not say
		{"freebsd", "amd64", ""},
		{"FreeBSD", "x86_64", ""},
		{"freebsd", "arm64", "runwhp runs freebsd/amd64"},
		{"windows", "amd64", `operating system "windows" cannot be used`},
	} {
		err := checkSystem(ConfigPlatform(&v1.ConfigFile{OS: c.os, Architecture: c.arch}))
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s/%s: %v, want %q", c.os, c.arch, err, c.want)
		}
	}
}
