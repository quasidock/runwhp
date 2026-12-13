//go:build windows

package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/emulator"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/platform"
)

// TestBuildPlatform: a build takes one platform, from lists as buildx's
// --platform takes them, and refuses two as buildx's docker driver does.
func TestBuildPlatform(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{""}, ""},
		{[]string{"linux/arm64"}, "linux/arm64"},
		{[]string{"linux/arm64, linux/aarch64"}, "linux/arm64"},
		{[]string{"linux/arm/v7", "linux/arm/v7"}, "linux/arm/v7"},
		{[]string{"linux/386"}, "linux/386"},
	} {
		p, err := buildPlatform(c.in...)
		got := ""
		if p != nil {
			got = platform.Format(*p)
		}
		if err != nil || got != c.want {
			t.Errorf("buildPlatform(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, in := range [][]string{{"linux/amd64,linux/arm64"}, {"linux/amd64", "linux/arm64"}} {
		if _, err := buildPlatform(in...); !errors.Is(err, errMultiPlatform) {
			t.Errorf("buildPlatform(%q): %v", in, err)
		}
	}
	if want := "Multi-platform build is not supported for the docker driver.\nSwitch to a different driver, or turn on the containerd image store, and try again.\nLearn more at https://docs.docker.com/go/build-multi-platform/"; errMultiPlatform.Error() != want {
		t.Errorf("the refusal: %q", errMultiPlatform)
	}
	for _, in := range []string{"bogus", "windows/amd64"} {
		if p, err := buildPlatform(in); err == nil {
			t.Errorf("buildPlatform(%q) = %v", in, p)
		}
	}
}

func TestRunPlatform(t *testing.T) {
	t.Setenv(defaultPlatformEnv, "")
	for _, c := range []struct{ flag, env, want string }{
		{"", "", ""},
		{"linux/arm64", "", "linux/arm64"},
		{"arm64", "", "linux/arm64"},
		{"", "linux/arm/v7", "linux/arm/v7"},
		{"linux/riscv64", "linux/arm/v7", "linux/riscv64"},
	} {
		t.Setenv(defaultPlatformEnv, c.env)
		var o runOptions
		o.platform = c.flag
		s, err := parseRunOptions(&o, false, []string{"alpine"})
		if err != nil {
			t.Errorf("%+v: %v", c, err)
			continue
		}
		got := ""
		if s.platform != nil {
			got = platform.Format(*s.platform)
		}
		if got != c.want {
			t.Errorf("%+v: platform %q", c, got)
		}
	}
	t.Setenv(defaultPlatformEnv, "")
	var o runOptions
	o.platform = "bogus"
	if _, err := parseRunOptions(&o, false, []string{"alpine"}); err == nil || err.Error() != `"bogus": unknown operating system or architecture: invalid argument` {
		t.Errorf("--platform bogus: %v", err)
	}
}

// putEmulators puts stand-in emulators for the pinned image in the store
// under root, as Ensure leaves them, and returns their layer's path.
func putEmulators(t *testing.T, root string) string {
	t.Helper()
	dir, err := emulator.Open(root).Dir(emulator.Default.Digest)
	if err != nil {
		t.Fatal(err)
	}
	diffID := "sha256:" + strings.Repeat("e", 64)
	os.MkdirAll(filepath.Join(dir, "sha256"), 0o755)
	path := filepath.Join(dir, "sha256", strings.Repeat("e", 64)+".ext4")
	os.WriteFile(path, []byte("ext4"), 0o644)
	rec, _ := json.Marshal(map[string]string{"repository": emulator.Default.Repository, "digest": emulator.Default.Digest, "layer": diffID})
	os.WriteFile(filepath.Join(dir, "emulator.json"), rec, 0o644)
	return path
}

func importImage(t *testing.T, root, ref, plat string) *image.Image {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "bin/sh", Mode: 0o755, Size: 2})
	tw.Write([]byte("sh"))
	tw.Close()
	p, err := platform.Parse(plat)
	if err != nil {
		t.Fatal(err)
	}
	img, err := image.Open(root).Import(&buf, ref, nil, "", &p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestResolvePlatform(t *testing.T) {
	root := t.TempDir()
	t.Setenv(emulator.EnvVar, "")
	ctx := context.Background()
	arm := importImage(t, root, "arm:1", "linux/arm64")
	amd := importImage(t, root, "amd:1", "linux/amd64")
	i386 := importImage(t, root, "i386:1", "linux/386")

	// Without emulators in the store, never fetches none.
	var cfg container.Config
	if err := resolvePlatform(ctx, root, &cfg, arm, nil, image.PullNever, nil); !errors.Is(err, emulator.ErrNotPresent) {
		t.Errorf("never, without emulators: %v", err)
	}
	path := putEmulators(t, root)

	var out bytes.Buffer
	cfg = container.Config{}
	if err := resolvePlatform(ctx, root, &cfg, arm, nil, image.PullNever, &out); err != nil {
		t.Fatal(err)
	}
	host := platform.Format(platform.Host())
	if cfg.Platform != "linux/arm64" || cfg.Emulator != path ||
		out.String() != "WARNING: The requested image's platform (linux/arm64) does not match the detected host platform ("+host+") and no specific platform was requested\n" {
		t.Errorf("arm64: platform %q, emulator %q, out %q", cfg.Platform, cfg.Emulator, out.String())
	}
	// Asked for, it is not warned of.
	out.Reset()
	arm64, _ := platform.Parse("linux/arm64")
	if err := resolvePlatform(ctx, root, &cfg, arm, &arm64, image.PullMissing, &out); err != nil || out.Len() != 0 {
		t.Errorf("arm64 asked for: %v, %q", err, out.String())
	}
	// The host's, and 386, run natively, unwarned.
	for _, img := range []*image.Image{amd, i386} {
		out.Reset()
		cfg = container.Config{}
		if err := resolvePlatform(ctx, root, &cfg, img, nil, image.PullNever, &out); err != nil || cfg.Emulator != "" || out.Len() != 0 {
			t.Errorf("%s: emulator %q, out %q, %v", img.Ref, cfg.Emulator, out.String(), err)
		}
	}
	if cfg.Platform != "linux/386" {
		t.Errorf("386's platform %q", cfg.Platform)
	}
	cfg = container.Config{}
	resolvePlatform(ctx, root, &cfg, amd, nil, image.PullNever, nil)
	if cfg.Platform != "" {
		t.Errorf("amd64's platform %q", cfg.Platform)
	}
}
