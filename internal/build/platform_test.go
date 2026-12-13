package build

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"
)

// armWorker is a fake worker with alpine:3.20's arm64 image as well.
func armWorker() *fakeWorker {
	w := newFakeWorker()
	arm := w.images["alpine:3.20"]
	arm.Architecture, arm.Variant = "arm64", "v8"
	w.images["alpine:3.20@linux/arm64"] = arm
	return w
}

var arm64 = &ocispecs.Platform{OS: "linux", Architecture: "arm64"}

// TestPlatform builds for linux/arm64 with a stage on the build's own
// platform: the bases asked for, each step's platform, the arguments as
// BuildKit gives them (out/_spike/i48/notes.md, S1), and the image's.
func TestPlatform(t *testing.T) {
	w := armWorker()
	src := newFakeRoot()
	src.files["/out"] = &fakeFile{mode: 0o755, data: "elf"}
	w.source = src
	res, _ := run(t, w, newMemCache(), Options{Dockerfile: dockerfile(`
FROM --platform=$BUILDPLATFORM alpine:3.20 AS tools
ARG TARGETPLATFORM BUILDPLATFORM
RUN echo tools
FROM tools AS more
RUN echo more
FROM alpine:3.20
ARG TARGETPLATFORM TARGETOS TARGETARCH TARGETVARIANT BUILDPLATFORM BUILDOS BUILDARCH BUILDVARIANT
RUN echo target
COPY --from=more /out /out
`), Platform: arm64})
	if want := []string{"alpine:3.20 linux/amd64", "alpine:3.20 linux/arm64"}; !slices.Equal(sorted(w.asked), want) {
		t.Errorf("bases asked %q, want %q", w.asked, want)
	}
	steps := map[string]*Step{}
	for _, s := range w.steps {
		if s.Run != nil {
			steps[s.Run.Args[len(s.Run.Args)-1]] = s
		}
	}
	for cmd, want := range map[string]string{"echo tools": "amd64", "echo more": "amd64", "echo target": "arm64"} {
		s := steps[cmd]
		if s == nil {
			t.Fatalf("no step %q among %q", cmd, slices.Collect(maps.Keys(steps)))
		}
		if s.Platform.OS != "linux" || s.Platform.Architecture != want || s.Platform.Variant != "" {
			t.Errorf("%q ran for %+v, want linux/%s", cmd, s.Platform, want)
		}
	}
	for cmd, envs := range map[string][]string{
		"echo tools": {"TARGETPLATFORM=linux/arm64", "BUILDPLATFORM=linux/amd64"},
		"echo target": {"TARGETPLATFORM=linux/arm64", "TARGETOS=linux", "TARGETARCH=arm64", "TARGETVARIANT=",
			"BUILDPLATFORM=linux/amd64", "BUILDOS=linux", "BUILDARCH=amd64", "BUILDVARIANT="},
	} {
		for _, e := range envs {
			if !slices.Contains(steps[cmd].Run.Env, e) {
				t.Errorf("%q: env %q lacks %s", cmd, steps[cmd].Run.Env, e)
			}
		}
	}
	img := built(t, res)
	if img.OS != "linux" || img.Architecture != "arm64" || img.Variant != "" {
		t.Errorf("image of %s/%s/%s", img.OS, img.Architecture, img.Variant)
	}

	// arm/v7 has a variant, which the image and TARGETVARIANT carry.
	w = newFakeWorker()
	v7 := w.images["alpine:3.20"]
	v7.Architecture, v7.Variant = "arm", "v7"
	w.images["alpine:3.20@linux/arm/v7"] = v7
	res, _ = run(t, w, newMemCache(), Options{Dockerfile: dockerfile(`
FROM alpine:3.20
ARG TARGETVARIANT
RUN echo $TARGETVARIANT
`), Platform: &ocispecs.Platform{OS: "linux", Architecture: "arm", Variant: "v7"}})
	if img := built(t, res); img.Architecture != "arm" || img.Variant != "v7" {
		t.Errorf("arm/v7 image of %s/%s", img.Architecture, img.Variant)
	}
	if !slices.Contains(w.steps[0].Run.Env, "TARGETVARIANT=v7") {
		t.Errorf("arm/v7 env %q", w.steps[0].Run.Env)
	}
}

// TestFromPlatform: FROM --platform names the stage's platform, after the
// global arguments, and the image's unless the build names one, as
// BuildKit's (dockerfile2llb's convert.go: implicitTarget); a platform not
// linux's, or not one at all, is refused.
func TestFromPlatform(t *testing.T) {
	df := dockerfile(`
ARG P=linux/arm64
FROM --platform=$P alpine:3.20
RUN echo hi
`)
	w := armWorker()
	res, _ := run(t, w, newMemCache(), Options{Dockerfile: df})
	if img := built(t, res); img.Architecture != "arm64" {
		t.Errorf("the image is of %s, want its stage's, arm64", img.Architecture)
	}
	if s := w.steps[0]; s.Platform.Architecture != "arm64" {
		t.Errorf("the step ran for %+v", s.Platform)
	}
	res, _ = run(t, armWorker(), newMemCache(), Options{Dockerfile: df, Platform: &ocispecs.Platform{OS: "linux", Architecture: "amd64"}})
	if img := built(t, res); img.Architecture != "amd64" {
		t.Errorf("--platform linux/amd64 made an image of %s", img.Architecture)
	}
	for _, tc := range []struct{ platform, want string }{
		{"bogus", `failed to parse platform bogus: "bogus": unknown operating system or architecture`},
		{"windows/amd64", "platform windows/amd64 is not supported"},
	} {
		_, err := Build(context.Background(), armWorker(), newMemCache(), Options{Now: clock(), Dockerfile: dockerfile(`
FROM --platform=` + tc.platform + ` alpine:3.20
RUN echo hi
`)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("FROM --platform=%s: %v, want %q", tc.platform, err, tc.want)
		}
	}
}

// TestPlatformCache: a build for the host's platform, named or not, keeps
// the cache keys it had before platforms; another platform's misses.
func TestPlatformCache(t *testing.T) {
	df := dockerfile(`
FROM alpine:3.20
RUN echo a
FROM scratch
COPY --from=0 /a /a
`)
	w, cache := armWorker(), newMemCache()
	w.source = newFakeRoot()
	w.source.files["/a"] = &fakeFile{mode: 0o644, data: "a"}
	first, _ := run(t, w, cache, Options{Dockerfile: df})
	keys := slices.Sorted(maps.Keys(cache.entries))
	second, out := run(t, w, cache, Options{Dockerfile: df, Platform: &ocispecs.Platform{OS: "linux", Architecture: "amd64"}})
	if w.count() != 2 || second.ID != first.ID || !slices.Equal(slices.Sorted(maps.Keys(cache.entries)), keys) {
		t.Errorf("--platform linux/amd64: %d steps, ID %s against %s\n%s", w.count(), second.ID, first.ID, out)
	}
	third, _ := run(t, w, cache, Options{Dockerfile: df, Platform: arm64})
	if w.count() != 4 || third.ID == first.ID {
		t.Errorf("--platform linux/arm64: %d steps, ID %s", w.count(), third.ID)
	}
	if img := built(t, third); img.Architecture != "arm64" {
		t.Errorf("scratch for arm64 made an image of %s", img.Architecture)
	}
}

func sorted(s []string) []string { return slices.Sorted(slices.Values(s)) }
