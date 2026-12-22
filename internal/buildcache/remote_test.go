package buildcache

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/image"
)

var amd64 = ocispec.Platform{OS: "linux", Architecture: "amd64"}

// testSource gives layers' files, one file, f, to a layer.
type testSource struct {
	files  map[string]string // by diff ID
	opened int
}

type testFiles string

func (f testFiles) Get(string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(f))), nil
}
func (testFiles) Close() error { return nil }

func (s *testSource) Open(d string, _ []string, _ []int64) (image.LayerFiles, error) {
	s.opened++
	return testFiles(s.files[d]), nil
}

// testBuild is a store with the layers of a build of four steps: a stage's,
// the image's two, and one that changed nothing.
type testBuild struct {
	is     *image.Store
	src    *testSource
	steps  []Entry
	layers []string // the image's
}

func key(i int) string { return fmt.Sprintf("%064x", i) }

func newTestBuild(t *testing.T) *testBuild {
	t.Helper()
	b := &testBuild{is: image.Open(t.TempDir()), src: &testSource{files: map[string]string{}}}
	created := time.Date(2026, 12, 22, 10, 0, 0, 123, time.UTC)
	for i := range 3 {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		body := strings.Repeat(fmt.Sprintf("layer %d\n", i), 1000)
		tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		io.WriteString(tw, body)
		tw.Close()
		d, _, err := b.is.ImportDiff(&buf)
		if err != nil {
			t.Fatal(err)
		}
		b.src.files[d] = body
		b.steps = append(b.steps, Entry{Key: key(3 - i), CreatedBy: fmt.Sprint("RUN ", i), DiffID: d, Created: created.Add(time.Duration(i) * time.Second)})
		if i > 0 {
			b.layers = append(b.layers, d)
		}
	}
	b.steps = append(b.steps, Entry{Key: key(9), CreatedBy: "RUN true", Created: created})
	return b
}

// export exports b's cache to spec, and returns its digest and what it
// logged.
func (b *testBuild) export(t *testing.T, is *image.Store, spec Spec, from ...*Source) (string, string) {
	t.Helper()
	var out strings.Builder
	x := &Export{Spec: spec, Images: is, Steps: b.steps, Layers: b.layers, From: from, Tmp: t.TempDir(),
		Files: func([]string) (image.FileSource, func()) { return b.src, func() {} },
		Log:   func(f string, a ...any) { fmt.Fprintf(&out, f+"\n", a...) }}
	d, err := x.Run(context.Background())
	if err != nil {
		t.Fatalf("exporting to %+v: %v\n%s", spec, err, out.String())
	}
	return d, out.String()
}

// testRegistry is a registry that counts the blobs sent to it and fetched
// from it.
func testRegistry(t *testing.T) (host string, sent, fetched *atomic.Int32) {
	sent, fetched = &atomic.Int32{}, &atomic.Int32{}
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/blobs/uploads"):
			sent.Add(1)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/"):
			fetched.Add(1)
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), sent, fetched
}

// TestExportImport exports a cache to a registry and to a directory, reads
// it into another store, and exports it again, from the first store and
// from the other: nothing is rebuilt or written.
func TestExportImport(t *testing.T) {
	ctx := context.Background()
	for _, typ := range []string{"registry", "local"} {
		for _, max := range []bool{false, true} {
			t.Run(fmt.Sprint(typ, " max=", max), func(t *testing.T) {
				b := newTestBuild(t)
				host, sent, fetched := testRegistry(t)
				spec := Spec{Type: typ, Max: max}
				if typ == "registry" {
					spec.Ref = host + "/team/cache:main"
				} else {
					spec.Dir = filepath.Join(t.TempDir(), "a", "cache")
				}
				first, _ := b.export(t, b.is, spec)
				layers := 2
				if max {
					layers = 3
				}
				if b.src.opened != layers {
					t.Errorf("%d layers written, want %d", b.src.opened, layers)
				}

				far := image.Open(t.TempDir())
				s, err := Import(ctx, far, spec, amd64)
				if err != nil {
					t.Fatal(err)
				}
				for i, want := range b.steps {
					e, ok := s.Lookup(want.Key)
					if !ok || e.DiffID != want.DiffID || !e.Created.Equal(want.Created) || e.CreatedBy != want.CreatedBy {
						t.Errorf("result %d: %+v, %v, want %+v", i, e, ok, want)
					}
				}
				if _, ok := s.Lookup(key(77)); ok {
					t.Error("a key the cache does not have was found")
				}
				if stage := b.steps[0].DiffID; s.Has(stage) != max {
					t.Errorf("the stage's layer is held: %v, want %v", s.Has(stage), max)
				}
				fetched.Store(0)
				for _, d := range b.layers {
					if err := s.Fetch(ctx, d); err != nil || !far.Layers.Has(d) || !far.Layers.HasSplit(d) {
						t.Errorf("fetching %s: %v", d, err)
					}
				}
				if n := int(fetched.Load()); typ == "registry" && n != 2 {
					t.Errorf("%d blobs fetched, want 2", n)
				}

				// Again, and from the store that read it, which lacks the
				// stage's layer.
				sent.Store(0)
				b.src.opened = 0
				for _, is := range []*image.Store{b.is, far} {
					if d, out := b.export(t, is, spec, s); d != first || b.src.opened != 0 || sent.Load() != 0 || strings.Contains(out, "left out") {
						t.Errorf("exported again: %s, want %s; %d layers written, %d blobs sent\n%s", d, first, b.src.opened, sent.Load(), out)
					}
				}
				if left, _ := filepath.Glob(filepath.Join(spec.Dir, "blobs", "sha256", "*.gz")); typ == "local" && len(left) != 0 {
					t.Errorf("spools left: %v", left)
				}
			})
		}
	}
}

// TestExportElsewhere exports a cache read from one place to another: the
// layers the store lacks come from the cache read, or are left out if it
// does not hold them, their results kept.
func TestExportElsewhere(t *testing.T) {
	ctx := context.Background()
	for _, max := range []bool{true, false} {
		b := newTestBuild(t)
		from := Spec{Type: "local", Dir: t.TempDir(), Max: max}
		b.export(t, b.is, from)
		far := image.Open(t.TempDir())
		s, err := Import(ctx, far, from, amd64)
		if err != nil {
			t.Fatal(err)
		}
		to := Spec{Type: "local", Dir: from.Dir, Tag: "other", Max: true}
		_, out := b.export(t, far, to, s)
		if strings.Contains(out, "left out") == max {
			t.Errorf("max %v:\n%s", max, out)
		}
		// Both tags are there.
		for _, spec := range []Spec{from, to} {
			s, err := Import(ctx, far, spec, amd64)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := s.Lookup(b.steps[0].Key); !ok || s.Has(b.steps[0].DiffID) != max {
				t.Errorf("max %v, %q: result %v, layer %v", max, spec.Tag, ok, s.Has(b.steps[0].DiffID))
			}
		}
	}
}

// TestInline reads the results in an image's configuration, pushed, or only
// in the store.
func TestInline(t *testing.T) {
	ctx := context.Background()
	b := newTestBuild(t)
	inline, err := Inline(b.steps)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"architecture": "amd64", "os": "linux", InlineKey: inline,
		"rootfs": map[string]any{"type": "layers", "diff_ids": b.layers}})
	host, _, _ := testRegistry(t)
	tag, _ := name.NewTag(host + "/team/app:1")
	if _, err := b.is.Record(tag.Name(), raw); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Type: "registry", Ref: tag.String()}
	s, err := Import(ctx, b.is, spec, amd64)
	if err != nil {
		t.Fatalf("an image only the store has: %v", err)
	}
	if e, ok := s.Lookup(b.steps[1].Key); !ok || e.DiffID != b.layers[0] {
		t.Errorf("the store's image: %+v, %v", e, ok)
	}
	if _, err := b.is.Push(ctx, tag, raw, b.src, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	far := image.Open(t.TempDir())
	if s, err = Import(ctx, far, spec, amd64); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Lookup(b.steps[0].Key); !ok || s.Has(b.steps[0].DiffID) {
		t.Error("the stage's result should be there, and its layer not")
	}
	for _, d := range b.layers {
		if err := s.Fetch(ctx, d); err != nil || !far.Layers.Has(d) {
			t.Errorf("fetching %s: %v", d, err)
		}
	}
}

// rawIndex is a manifest a registry takes as it is.
type rawIndex struct {
	data string
	mt   types.MediaType
}

func (r rawIndex) RawManifest() ([]byte, error)        { return []byte(r.data), nil }
func (r rawIndex) MediaType() (types.MediaType, error) { return r.mt, nil }

// TestImportForeign refuses what is no cache of runwhp's, and says what it
// is.
func TestImportForeign(t *testing.T) {
	ctx := context.Background()
	b := newTestBuild(t)
	host, _, _ := testRegistry(t)
	ref := func(s string) string { return host + "/x/" + s }
	raw, _ := json.Marshal(map[string]any{"architecture": "amd64", "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": b.layers}})
	plain, _ := name.NewTag(ref("plain:1"))
	if _, err := b.is.Push(ctx, plain, raw, b.src, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	bk, _ := name.NewTag(ref("buildkit:1"))
	d := "sha256:" + strings.Repeat("a", 64)
	// As BuildKit's registry exporter writes one: an index of its blobs.
	if err := remote.Put(bk, rawIndex{`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.buildkit.cacheconfig.v0","digest":"` + d + `","size":1}]}`, types.OCIImageIndex}); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	for _, tt := range []struct {
		spec Spec
		is   error
		want string
	}{
		{Spec{Type: "registry", Ref: ref("plain:1")}, errNoCache, ""},
		{Spec{Type: "registry", Ref: ref("buildkit:1")}, image.ErrBuildKitCache, ""},
		{Spec{Type: "registry", Ref: ref("none:1")}, nil, "NAME_UNKNOWN"},
		{Spec{Type: "registry", Ref: "localhost:1/none:1"}, nil, "localhost:1"},
		{Spec{Type: "local", Dir: filepath.Join(empty, "none")}, os.ErrNotExist, ""},
		{Spec{Type: "local", Dir: empty}, os.ErrNotExist, ""},
	} {
		_, err := Import(ctx, image.Open(t.TempDir()), tt.spec, amd64)
		if err == nil || tt.is != nil && !errors.Is(err, tt.is) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%+v: %v", tt.spec, err)
		}
	}
}

// TestImportWrong has a blob that is not its layer's: it does not get into
// the store.
func TestImportWrong(t *testing.T) {
	ctx := context.Background()
	b := newTestBuild(t)
	spec := Spec{Type: "local", Dir: t.TempDir()}
	b.export(t, b.is, spec)
	far := image.Open(t.TempDir())
	s, err := Import(ctx, far, spec, amd64)
	if err != nil {
		t.Fatal(err)
	}
	one, two := s.blobs[b.layers[0]], s.blobs[b.layers[1]]
	data, _ := os.ReadFile(layout{spec.Dir}.blob(two.Digest))
	if err := os.WriteFile(layout{spec.Dir}.blob(one.Digest), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Fetch(ctx, b.layers[0]); err == nil || far.Layers.Has(b.layers[0]) {
		t.Errorf("a blob of another layer was taken: %v", err)
	}
	if err := s.Fetch(ctx, b.layers[1]); err != nil {
		t.Error(err)
	}
}

func TestParseSpec(t *testing.T) {
	for _, tt := range []struct {
		in   string
		to   bool
		want Spec
		err  string
	}{
		{in: "reg.io/app:cache", want: Spec{Type: "registry", Ref: "reg.io/app:cache"}},
		{in: "type=registry,ref=reg.io/app:cache", want: Spec{Type: "registry", Ref: "reg.io/app:cache"}},
		{in: "type=local,src=C:\\c,tag=x", want: Spec{Type: "local", Dir: "C:\\c", Tag: "x"}},
		{in: `type=local,"src=a,b"`, want: Spec{Type: "local", Dir: "a,b"}},
		{in: "type=registry", err: "registry cache importer requires ref"},
		{in: "type=local", err: "local cache importer requires src"},
		{in: "ref=alpine:3.20", err: `type required for "ref=alpine:3.20"`},
		{in: "type=foo,ref=x", err: "unknown cache importer: foo"},
		{in: "type=gha", err: "type gha is not supported"},
		{in: "type=registry,ref=x,mode=max", err: "mode is not supported"},
		{in: "type=inline", err: "name the image"},
		{to: true, in: "type=inline", want: Spec{Type: "inline"}},
		{to: true, in: "inline", want: Spec{Type: "inline"}},
		{to: true, in: "type=registry,ref=r,mode=max,ignore-error=true,compression=gzip,oci-mediatypes=true,image-manifest=true", want: Spec{Type: "registry", Ref: "r", Max: true, IgnoreError: true}},
		{to: true, in: "type=local,dest=d,mode=min", want: Spec{Type: "local", Dir: "d"}},
		{to: true, in: "type=local,src=d", err: "src is not supported"},
		{to: true, in: "type=local", err: "local cache exporter requires dest"},
		{to: true, in: "type=registry,ref=r,mode=all", err: "want min or max"},
		{to: true, in: "type=registry,ref=r,compression=zstd", err: "compression zstd is not supported"},
		{to: true, in: "type=s3,bucket=b", err: "type s3 is not supported"},
		{to: true, in: "type=registry,ref=r,registry.insecure=true", err: "registry.insecure is not supported"},
	} {
		parse := ParseFrom
		if tt.to {
			parse = ParseTo
		}
		got, err := parse(tt.in)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%s: %v, want %q", tt.in, err, tt.err)
			}
		} else if err != nil || got != tt.want {
			t.Errorf("%s: %+v, %v, want %+v", tt.in, got, err, tt.want)
		}
	}
	// Sorted, whatever order the steps ended in.
	b := newTestBuild(t)
	one, _ := Inline(b.steps)
	slices.Reverse(b.steps)
	if two, _ := Inline(b.steps); !bytes.Equal(one, two) {
		t.Errorf("the order of the steps is in the cache:\n%s\n%s", one, two)
	}
}
