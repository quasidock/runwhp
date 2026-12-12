package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/build"
)

func TestParseBuildContexts(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "afile"), nil, 0o644)
	m, done, err := parseBuildContexts(context.Background(), []string{"extra=" + dir, "docker.io/library/alpine=docker-image://busybox:1.36", "b:1=docker-image://busybox@sha256:" + strings.Repeat("a", 64)}, build.FetchOptions{TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if m["extra"].Dir == nil || m["alpine"].Image != "busybox:1.36" || !strings.HasPrefix(m["b:1"].Image, "busybox@sha256:") {
		t.Errorf("contexts %+v", m)
	}
	for _, c := range []struct{ flag, want string }{
		{"=" + dir, "invalid context name : invalid reference format"},
		{"extra", "invalid context value: extra, expected key=value"},
		{"Extra=" + dir, "invalid context name Extra: invalid reference format: repository name (library/Extra) must be lowercase"},
		{"x=foo://bar", "failed to get build context x: stat foo://bar: no such file or directory"},
		{"x=" + filepath.Join(dir, "nope"), "failed to get build context x: stat " + filepath.Join(dir, "nope") + ": no such file or directory"},
		{"x=" + filepath.Join(dir, "afile"), "is not a directory"},
		{"x=oci-layout://store", "oci-layout:// contexts are not supported"},
		{"x=docker-image://UPPER", "invalid context x: UPPER"},
	} {
		if _, _, err := parseBuildContexts(context.Background(), []string{c.flag}, build.FetchOptions{TempDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.flag, err, c.want)
		}
	}
}
