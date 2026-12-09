package image

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/go-containerregistry/pkg/v1/validate"

	"github.com/quasidock/runwhp/internal/layer"
)

// TestPush pushes an image as docker push does: v2 schema 2, gzip layers,
// the configuration as it is; again, rebuilding and uploading nothing; and
// to another repository, mounting its layers from the first.
func TestPush(t *testing.T) {
	var uploads, mounts atomic.Int32
	var declineMounts atomic.Bool
	reg := registry.New()
	// The registry keeps blobs for all its repositories; a repository has
	// one only once it was uploaded or mounted there, as with Docker's.
	var linkMu sync.Mutex
	linked := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/blobs/")
		link := ""
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(rest, "uploads"):
			if d := r.URL.Query().Get("mount"); d != "" {
				mounts.Add(1)
				linkMu.Lock()
				has := linked[r.URL.Query().Get("from")+"@"+d]
				if has && !declineMounts.Load() {
					// Mounted, as Docker's registry mounts: ggcr's
					// in-memory one does not.
					linked[repo+"@"+d] = true
					linkMu.Unlock()
					w.Header().Set("Location", "/v2/"+repo+"/blobs/"+d)
					w.Header().Set("Docker-Content-Digest", d)
					w.WriteHeader(http.StatusCreated)
					return
				}
				linkMu.Unlock()
				// As a registry that will not mount: an upload starts.
				r.URL.RawQuery = ""
			} else {
				uploads.Add(1)
			}
		case r.Method == http.MethodPut && strings.HasPrefix(rest, "uploads"):
			link = repo + "@" + r.URL.Query().Get("digest")
		case (r.Method == http.MethodHead || r.Method == http.MethodGet) && strings.HasPrefix(rest, "sha256:"):
			linkMu.Lock()
			ok := linked[repo+"@"+rest]
			linkMu.Unlock()
			if !ok {
				http.Error(w, `{"errors":[{"code":"BLOB_UNKNOWN"}]}`, http.StatusNotFound)
				return
			}
		}
		rec := &statusRecorder{ResponseWriter: w}
		reg.ServeHTTP(rec, r)
		if link != "" && rec.code == http.StatusCreated {
			linkMu.Lock()
			linked[link] = true
			linkMu.Unlock()
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	s := Open(t.TempDir())
	l1 := tarLayer(t, entry{name: "dir/", dir: true}, entry{name: "dir/a", body: "alpha"})
	l2 := tarLayer(t, entry{name: "b", body: strings.Repeat("bravo", 1000)})
	var diffIDs []string
	src := &mapSource{files: map[string]map[string][]byte{}}
	for _, l := range []v1.Layer{l1, l2} {
		rc, _ := l.Uncompressed()
		data, _ := io.ReadAll(rc)
		d, _, err := s.ImportDiff(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		diffIDs = append(diffIDs, d)
	}
	src.files[diffIDs[0]] = map[string][]byte{"dir/a": []byte("alpha")}
	src.files[diffIDs[1]] = map[string][]byte{"b": []byte(strings.Repeat("bravo", 1000))}
	cfg := map[string]any{
		"architecture": "amd64", "os": "linux", "config": map[string]any{"Cmd": []string{"true"}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": append(diffIDs, layer.EmptyDiffID)},
	}
	raw, _ := json.Marshal(cfg)
	id, err := s.PutConfig(raw)
	if err != nil {
		t.Fatal(err)
	}

	tag, _ := name.NewTag(host + "/pushed/img:1")
	tmp := t.TempDir()
	var mu sync.Mutex
	statuses := map[string]string{}
	status := func(d, st string) {
		mu.Lock()
		statuses[d] = st
		mu.Unlock()
	}
	first, err := s.Push(context.Background(), tag, raw, src, tmp, status)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 3 || statuses[diffIDs[0]] != "Pushed" || uploads.Load() != 4 {
		t.Errorf("statuses %v, %d uploads", statuses, uploads.Load())
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("spools left: %v", left)
	}

	img, err := remote.Image(tag)
	if err != nil {
		t.Fatal(err)
	}
	if mt, _ := img.MediaType(); mt != types.DockerManifestSchema2 {
		t.Errorf("manifest media type %s", mt)
	}
	if got, _ := img.ConfigName(); got.String() != id {
		t.Errorf("pushed with ID %s, want %s", got, id)
	}
	if err := validate.Image(img); err != nil {
		t.Errorf("validate: %v", err)
	}
	ls, _ := img.Layers()
	for i, l := range ls {
		if mt, _ := l.MediaType(); mt != types.DockerLayer {
			t.Errorf("layer %d: %s", i, mt)
		}
	}
	m, _ := img.RawManifest()
	if d, _ := img.Digest(); d.String() != first.Digest || len(m) != first.Size || !bytes.Contains(m, []byte("\n   \"schemaVersion\"")) {
		t.Errorf("manifest %s, %d bytes:\n%s", d, len(m), m)
	}

	// Again: the same manifest, nothing uploaded, and nothing rebuilt: the
	// push recorded its blobs.
	uploads.Store(0)
	src.opened.Store(0)
	second, err := s.Push(context.Background(), tag, raw, src, tmp, status)
	if err != nil {
		t.Fatal(err)
	}
	if second.Digest != first.Digest || uploads.Load() != 0 || src.opened.Load() != 0 ||
		statuses[diffIDs[0]] != "Layer already exists" || statuses[diffIDs[1]] != "Layer already exists" {
		t.Errorf("second push: %s, %d uploads, %d layers rebuilt, statuses %v", second.Digest, uploads.Load(), src.opened.Load(), statuses)
	}

	// To another repository of the registry: the layers are mounted from
	// the first, and the manifest names the same blobs.
	uploads.Store(0)
	mounted, _ := name.NewTag(host + "/pushed/mounted:1")
	third, err := s.Push(context.Background(), mounted, raw, src, tmp, status)
	if err != nil {
		t.Fatal(err)
	}
	if third.Digest != first.Digest || mounts.Load() != 2 || src.opened.Load() != 0 ||
		statuses[diffIDs[0]] != "Mounted from pushed/img" || statuses[diffIDs[1]] != "Mounted from pushed/img" {
		t.Errorf("push to another repository: %s, %d mounts, %d layers rebuilt, statuses %v", third.Digest, mounts.Load(), src.opened.Load(), statuses)
	}
	if srcs := s.Layers.SourcesOf(diffIDs[0], host, "pushed/mounted"); len(srcs) == 0 || srcs[0].Repository != "pushed/mounted" {
		t.Errorf("the mounted blob was not recorded: %+v", srcs)
	}

	// A registry that declines to mount: the layers are rebuilt and sent,
	// and get the digests they had.
	declineMounts.Store(true)
	declined, _ := name.NewTag(host + "/pushed/declined:1")
	if fourth, err := s.Push(context.Background(), declined, raw, src, tmp, status); err != nil || fourth.Digest != first.Digest || src.opened.Load() != 2 || statuses[diffIDs[0]] != "Pushed" {
		t.Errorf("push where mounts are declined: %+v, %v, %d layers rebuilt, statuses %v", fourth, err, src.opened.Load(), statuses)
	}
	declineMounts.Store(false)

	// A layer rebuilt wrong fails the push, which puts no manifest. The
	// layers' sources go, so that they are rebuilt.
	for _, d := range diffIDs {
		p, _ := s.Layers.SourcesPath(d)
		os.Remove(p)
	}
	src.lie = "b"
	other, _ := name.NewTag(host + "/pushed/other:1")
	if _, err := s.Push(context.Background(), other, raw, src, tmp, nil); err == nil {
		t.Error("a layer rebuilt from the wrong contents was pushed")
	}
	if _, err := remote.Head(other); err == nil {
		t.Error("a failed push left a manifest")
	}
}

// statusRecorder notes the status a handler answers with.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}
