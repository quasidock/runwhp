//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/containerd/platforms"
	"github.com/moby/buildkit/solver/pb"
	"github.com/opencontainers/go-digest"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"
)

// TestServes: the local store gives an image of the platform being
// resolved, as Docker's store matches it, or of any linux platform when
// no resolution says.
func TestServes(t *testing.T) {
	arm64 := platforms.MustParse("linux/arm64")
	v7 := platforms.MustParse("linux/arm/v7")
	v6 := platforms.MustParse("linux/arm/v6")
	amd64 := platforms.MustParse("linux/amd64")
	for _, c := range []struct {
		want *ocispecs.Platform
		have ocispecs.Platform
		ok   bool
	}{
		{nil, arm64, true},
		{nil, amd64, true},
		{nil, ocispecs.Platform{OS: "windows", Architecture: "amd64"}, false},
		{&arm64, arm64, true},
		{&arm64, platforms.Normalize(ocispecs.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}), true},
		{&arm64, amd64, false},
		{&amd64, arm64, false},
		{&amd64, amd64, true},
		{&v7, v6, true},
		{&v6, v7, false},
	} {
		ctx := context.Background()
		if c.want != nil {
			ctx = withPlatform(ctx, *c.want)
		}
		if got := serves(ctx, c.have); got != c.ok {
			t.Errorf("resolving %v, an image of %s: served %v", c.want, platforms.Format(c.have), got)
		}
	}
}

// TestPickImage: of an index, the store loads the host's platform's image,
// else the first, and the platforms listed leave attestations out.
func TestPickImage(t *testing.T) {
	desc := func(p string) ocispecs.Descriptor {
		pl := platforms.MustParse(p)
		return ocispecs.Descriptor{Digest: digest.Digest("sha256:" + p), Platform: &pl}
	}
	att := ocispecs.Descriptor{Digest: "sha256:att", Platform: &ocispecs.Platform{OS: "unknown", Architecture: "unknown"},
		Annotations: map[string]string{attestationTypeKey: attestationManifest}}
	for _, c := range []struct {
		in   []ocispecs.Descriptor
		want string
		all  []string
	}{
		{[]ocispecs.Descriptor{desc("linux/arm64"), att}, "sha256:linux/arm64", []string{"linux/arm64"}},
		{[]ocispecs.Descriptor{desc("linux/arm64"), desc("linux/amd64"), att, att}, "sha256:linux/amd64", []string{"linux/arm64", "linux/amd64"}},
		{[]ocispecs.Descriptor{desc("linux/riscv64"), desc("linux/arm/v7")}, "sha256:linux/riscv64", []string{"linux/riscv64", "linux/arm/v7"}},
		{[]ocispecs.Descriptor{desc("linux/386"), desc("linux/amd64")}, "sha256:linux/amd64", []string{"linux/386", "linux/amd64"}},
	} {
		got, all, ok := pickImage(c.in)
		if !ok || string(got.Digest) != c.want || !slices.Equal(all, c.all) {
			t.Errorf("pickImage: %s %q %v; want %s %q", got.Digest, all, ok, c.want, c.all)
		}
	}
	if _, _, ok := pickImage([]ocispecs.Descriptor{att}); ok {
		t.Error("an index of attestations alone gave an image")
	}
}

// TestRunsFreeBSD: a RUN of a FreeBSD image is told from its other steps,
// and from Linux's.
func TestRunsFreeBSD(t *testing.T) {
	exec, file := &pb.Op_Exec{Exec: &pb.ExecOp{}}, &pb.Op_File{File: &pb.FileOp{}}
	bsd, linux := &pb.Platform{OS: "freebsd", Architecture: "amd64"}, &pb.Platform{OS: "linux", Architecture: "amd64"}
	for i, c := range []struct {
		op   *pb.Op
		want bool
	}{
		{&pb.Op{Op: exec, Platform: bsd}, true}, {&pb.Op{Op: file, Platform: bsd}, false},
		{&pb.Op{Op: exec, Platform: linux}, false}, {&pb.Op{Op: exec}, false},
	} {
		if got := runsFreeBSD(c.op); got != c.want {
			t.Errorf("%d: %v", i, got)
		}
	}
}

// TestEmulatedPlatforms: the worker lists the platforms the emulators it
// finds run, besides the native ones, in Docker Desktop's order.
func TestEmulatedPlatforms(t *testing.T) {
	native := []ocispecs.Platform{platforms.MustParse("linux/amd64"), platforms.MustParse("linux/amd64/v2"), platforms.MustParse("linux/386")}
	all := func(string) (string, error) { return "/usr/bin/x", nil }
	var got []string
	for _, p := range emulatedPlatforms(native, all) {
		got = append(got, platforms.Format(p))
	}
	if want := []string{"linux/arm64", "linux/riscv64", "linux/ppc64le", "linux/s390x", "linux/arm/v7", "linux/arm/v6"}; !slices.Equal(got, want) {
		t.Errorf("all emulators: %q, want %q", got, want)
	}
	some := func(name string) (string, error) {
		if name == "buildkit-qemu-aarch64" {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	if got := emulatedPlatforms(native[:1], some); len(got) != 1 || platforms.Format(got[0]) != "linux/arm64" {
		t.Errorf("aarch64 alone: %v", got)
	}
	if got := emulatedPlatforms(native, func(string) (string, error) { return "", os.ErrNotExist }); len(got) != 0 {
		t.Errorf("no emulators: %v", got)
	}
}
