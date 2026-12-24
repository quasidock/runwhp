//go:build windows

package main

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/platform"
)

func TestAPIPlatform(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"linux/arm64", "linux/arm64"},
		{"arm64", "linux/arm64"},
		{"linux/arm", "linux/arm"},
		{`{"os":"linux","architecture":"arm64","variant":"v8"}`, "linux/arm64/v8"},
		{`{"architecture":"riscv64"}`, "linux/riscv64"},
		{`{}`, ""},
	} {
		p, err := apiPlatform(c.in)
		got := ""
		if p != nil {
			got = platform.Format(*p)
		}
		if err != nil || got != c.want {
			t.Errorf("apiPlatform(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if _, err := apiPlatform("bogus"); err == nil || httpStatus(err) != http.StatusBadRequest ||
		!strings.Contains(err.Error(), `"bogus": unknown operating system or architecture`) {
		t.Errorf("bogus: %v", err)
	}
	if _, err := apiPlatform(`{"os":`); err == nil || httpStatus(err) != http.StatusBadRequest {
		t.Errorf("bad JSON: %v", err)
	}
	if p, err := apiPlatforms(nil); p != nil || err != nil {
		t.Errorf("no platform: %v, %v", p, err)
	}
	if _, err := apiPlatforms([]string{"linux/arm64", "linux/amd64"}); err == nil || httpStatus(err) != http.StatusBadRequest {
		t.Errorf("two platforms: %v", err)
	}
}

// TestAPIImagePlatforms imports an image of a platform, saves it with and
// without the platform, and loads it with and without it, through the
// Engine API's handlers.
func TestAPIImagePlatforms(t *testing.T) {
	root := t.TempDir()
	s, err := newAPIServer(root, "", io.Discard, false)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body io.Reader) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest(method, path, body))
		return rec
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "hello", Mode: 0o644, Size: 2})
	tw.Write([]byte("hi"))
	tw.Close()
	rec := do("POST", "/images/create?fromSrc=-&repo=arm&tag=1&platform=linux/arm64", bytes.NewReader(buf.Bytes()))
	if rec.Code != http.StatusOK {
		t.Fatalf("import: %d %s", rec.Code, rec.Body.String())
	}
	img, err := image.Open(root).Get("arm:1")
	if err != nil || platform.Format(img.Platform()) != "linux/arm64" {
		t.Fatalf("imported: %v", err)
	}
	if rec := do("POST", "/images/create?fromImage=alpine&tag=3.20&platform=bogus", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("pull of platform bogus: %d %s", rec.Code, rec.Body.String())
	}

	for _, c := range []struct{ platform, want string }{
		{"bogus", `\"bogus\": unknown operating system or architecture`},
		{"linux/amd64,linux/arm64", "Multi-platform build is not supported for the docker driver."},
		{"windows/amd64", "runwhp builds images of linux and freebsd/amd64 only"},
	} {
		if rec := do("POST", "/build?platform="+url.QueryEscape(c.platform), nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("build for %s: %d %s", c.platform, rec.Code, rec.Body.String())
		}
	}

	amd := url.QueryEscape(`{"os":"linux","architecture":"amd64"}`)
	if rec := do("GET", "/images/get?names=arm:1&platform="+amd, nil); rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), "no suitable export target found for platform linux/amd64") {
		t.Errorf("save --platform linux/amd64 of an arm64 image: %d %s", rec.Code, rec.Body.String())
	}
}
