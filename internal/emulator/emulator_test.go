package emulator

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/quasidock/runwhp/internal/platform"
)

func testRegistry(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), &n
}

func tarLayer(t *testing.T, files map[string]string) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "usr/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "usr/bin/", Typeflag: tar.TypeDir, Mode: 0o755})
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))})
		tw.Write([]byte(body))
	}
	tw.Close()
	data := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// binfmtImage is an image shaped as tonistiigi/binfmt's: emulators in the
// first layer, the installer in the second.
func binfmtImage(t *testing.T) v1.Image {
	t.Helper()
	img, err := mutate.AppendLayers(empty.Image,
		tarLayer(t, map[string]string{"usr/bin/qemu-aarch64": "aarch64", "usr/bin/qemu-arm": "arm"}),
		tarLayer(t, map[string]string{"usr/bin/binfmt": "installer"}))
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture = "linux", "amd64"
	img, err = mutate.ConfigFile(img, cf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestEnsure(t *testing.T) {
	host, requests := testRegistry(t)
	ctx := context.Background()
	img := binfmtImage(t)
	repo := host + "/tonistiigi/binfmt"
	r, _ := name.ParseReference(repo + ":qemu")
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
	d, _ := img.Digest()
	p := Pin{Repository: repo, Tag: "qemu", Digest: d.String()}

	s := Open(t.TempDir())
	var progress bytes.Buffer
	s.Progress = &progress
	if _, err := s.Ensure(ctx, p, false); !errors.Is(err, ErrNotPresent) {
		t.Fatalf("Ensure without fetching: %v", err)
	}
	path, err := s.Ensure(ctx, p, true)
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	if !strings.HasSuffix(path, strings.TrimPrefix(cf.RootFS.DiffIDs[0].String(), "sha256:")+".ext4") {
		t.Errorf("path %s is not the first layer's", path)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		t.Errorf("the ext4 image: %v", err)
	}
	if !strings.Contains(progress.String(), "pulled emulators qemu") {
		t.Errorf("progress:\n%s", progress.String())
	}
	before := requests.Load()
	if again, err := s.Ensure(ctx, p, true); err != nil || again != path || requests.Load() != before {
		t.Errorf("a second Ensure fetched again: %v", err)
	}
	if got, err := s.Path(p); err != nil || got != path {
		t.Errorf("Path = %s, %v", got, err)
	}
	if ds, _ := s.List(); len(ds) != 1 || ds[0] != p.Digest {
		t.Errorf("List = %v", ds)
	}
	if err := s.Remove(p.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Path(p); !errors.Is(err, ErrNotPresent) {
		t.Errorf("Path after Remove: %v", err)
	}

	// An index by digest gives its linux/amd64 image.
	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}})
	ir, _ := name.ParseReference(repo + ":index")
	if err := remote.WriteIndex(ir, idx); err != nil {
		t.Fatal(err)
	}
	id, _ := idx.Digest()
	ip, err := Parse(repo + "@" + id.String())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Ensure(ctx, ip, true); err != nil || !strings.HasSuffix(got, strings.TrimPrefix(cf.RootFS.DiffIDs[0].String(), "sha256:")+".ext4") {
		t.Errorf("Ensure of an index: %s, %v", got, err)
	}

	// A digest the repository does not have.
	missing := Pin{Repository: repo, Digest: "sha256:" + strings.Repeat("0", 64)}
	if _, err := s.Ensure(ctx, missing, true); err == nil {
		t.Error("fetched a digest the registry does not have")
	}
}

func TestParse(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	for _, c := range []struct {
		in   string
		want Pin
	}{
		{"", Default},
		{"localhost:5000/tonistiigi/binfmt", Pin{"localhost:5000/tonistiigi/binfmt", Default.Tag, Default.Digest}},
		{"mirror.example/binfmt@" + d, Pin{"mirror.example/binfmt", "", d}},
		{"tonistiigi/binfmt", Pin{"index.docker.io/tonistiigi/binfmt", Default.Tag, Default.Digest}},
	} {
		got, err := Parse(c.in)
		if err != nil || got != c.want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"tonistiigi/binfmt:latest", "x@sha256:1", "UPPER/case"} {
		if _, err := Parse(bad); err == nil || !strings.Contains(err.Error(), EnvVar) {
			t.Errorf("Parse(%q): %v", bad, err)
		}
	}
	if _, err := Default.Reference(); err != nil {
		t.Errorf("Default's reference: %v", err)
	}
}

func TestHandlers(t *testing.T) {
	b := Handlers[0].Binfmt()
	want := `:qemu-aarch64:M::\x7f\x45\x4c\x46\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\xb7\x00:` +
		`\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff:/emu/usr/bin/qemu-aarch64:POCF`
	if got := b.Register("/emu" + b.Interpreter); got != want {
		t.Errorf("Register:\n%s\nwant\n%s", got, want)
	}
	if all := Binfmts(nil); len(all) != len(Handlers) {
		t.Errorf("Binfmts(nil) has %d", len(all))
	}
	arm, _ := platform.Parse("linux/arm/v6")
	if bs := Binfmts(&arm); len(bs) != 1 || bs[0].Name != "qemu-arm" {
		t.Errorf("Binfmts(arm/v6) = %v", bs)
	}
	for _, h := range Handlers {
		if len(h.Magic) != len(h.Mask) || len(h.Magic)%2 != 0 {
			t.Errorf("%s: magic and mask of %d and %d digits", h.Name, len(h.Magic), len(h.Mask))
		}
	}
	for _, c := range []struct {
		p              string
		needed, served bool
	}{
		{"linux/amd64", false, false},
		{"linux/386", false, false},
		{"linux/arm64", true, true},
		{"linux/arm64/v8", true, true},
		{"linux/arm/v6", true, true},
		{"linux/riscv64", true, true},
		{"linux/s390x", true, true},
		{"linux/ppc64le", true, true},
		{"linux/mips", true, false},
	} {
		p, _ := platform.Parse(c.p)
		if Needed(p) != c.needed || Serves(p) != c.served {
			t.Errorf("%s: Needed %v, Serves %v", c.p, Needed(p), Serves(p))
		}
	}
}
