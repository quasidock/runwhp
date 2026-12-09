package image

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// A pull records each layer it fetches as a source of it, with the blob's
// digest and its repository; a pull from another repository of a layer
// already stored adds that repository only when its blob is one recorded,
// as a blob compressed otherwise was never checked against the diffID.
func TestPullRecordsSources(t *testing.T) {
	host, _ := testRegistry(t)
	base := tarLayer(t, entry{name: "a", body: "base"})
	top := tarLayer(t, entry{name: "b", body: "top"})
	push(t, host+"/test/a:1", "amd64", base, top)

	s := Open(t.TempDir())
	ctx := context.Background()
	img, err := s.Pull(ctx, host+"/test/a:1")
	if err != nil {
		t.Fatal(err)
	}
	diffIDs, _ := img.Layers()
	want := func(i int, blob v1.Layer, repos ...string) {
		t.Helper()
		d, _ := blob.Digest()
		n, _ := blob.Size()
		srcs, err := s.Layers.Sources(diffIDs[i])
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, src := range srcs {
			if src.Digest != d.String() || src.Size != n || src.Registry != host || !strings.Contains(src.MediaType, "gzip") {
				t.Errorf("layer %d: source %+v, want blob %s of %d bytes", i, src, d, n)
			}
			got = append(got, src.Repository)
		}
		if strings.Join(got, " ") != strings.Join(repos, " ") {
			t.Errorf("layer %d: sources in %v, want %v", i, got, repos)
		}
	}
	want(0, base, "test/a")
	want(1, top, "test/a")

	// The same base blob in test/b, and the top layer compressed otherwise.
	rc, err := top.Uncompressed()
	if err != nil {
		t.Fatal(err)
	}
	tarBytes, _ := io.ReadAll(rc)
	rc.Close()
	other, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(tarBytes)), nil
	}, tarball.WithCompressionLevel(9))
	if err != nil {
		t.Fatal(err)
	}
	if od, _ := other.Digest(); func() bool { td, _ := top.Digest(); return od == td }() {
		t.Fatal("the top layer compressed the same at level 9")
	}
	push(t, host+"/test/b:1", "amd64", base, other)
	if _, err := s.Pull(ctx, host+"/test/b:1"); err != nil {
		t.Fatal(err)
	}
	want(0, base, "test/b", "test/a")
	want(1, top, "test/a")

	// Pulling again changes nothing.
	if _, err := s.Pull(ctx, host+"/test/b:1"); err != nil {
		t.Fatal(err)
	}
	want(0, base, "test/b", "test/a")
}
