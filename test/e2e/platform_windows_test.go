//go:build windows

package e2e

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/quasidock/runwhp/internal/emulator"
)

// testPlatforms are the platforms the mirror's multi-platform alpine:3.20
// holds: the host's, two emulated ones and one the host runs natively.
var testPlatforms = []v1.Platform{
	{OS: "linux", Architecture: "amd64"},
	{OS: "linux", Architecture: "arm64"},
	{OS: "linux", Architecture: "arm", Variant: "v7"},
	{OS: "linux", Architecture: "386"},
}

// e2eImages is where images fetched from Docker Hub are kept.
func e2eImages(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "out", "e2e-images"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// cachedPlatformImage is ref's image of platform p from out\e2e-images,
// which it is first fetched into.
func cachedPlatformImage(t *testing.T, ref string, p v1.Platform) v1.Image {
	t.Helper()
	if p.Architecture == "amd64" {
		return cachedImage(t, ref)
	}
	m := mirrorRefOf(ref + "@" + p.String())
	m.Lock()
	defer m.Unlock()
	dir := e2eImages(t)
	path := filepath.Join(dir, strings.NewReplacer("/", "_", ":", "_").Replace(ref+"_"+p.Architecture+p.Variant)+".tar")
	if _, err := os.Stat(path); err != nil {
		img, err := remote.Image(parseRef(t, ref), remote.WithPlatform(p))
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(dir, 0o755)
		tmp := path + ".tmp"
		if err := tarball.WriteToFile(tmp, parseRef(t, ref), img); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	img, err := tarball.ImageFromPath(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// mirroredPlatforms serves an index of ref's testPlatforms images from the
// mirror, as platforms/REF, and returns its reference there.
func mirroredPlatforms(t *testing.T, ref string) string {
	t.Helper()
	mirrored(t, ref) // the mirror, started
	key := "platforms/" + ref
	m := mirrorRefOf(key)
	m.Lock()
	defer m.Unlock()
	there := mirror.host + "/" + key
	if m.pushed {
		return there
	}
	idx := mutate.IndexMediaType(empty.Index, types.DockerManifestList)
	for _, p := range testPlatforms {
		img := cachedPlatformImage(t, ref, p)
		cf, err := img.ConfigFile()
		if err != nil {
			t.Fatal(err)
		}
		pl := v1.Platform{OS: cf.OS, Architecture: cf.Architecture, Variant: cf.Variant}
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &pl}})
	}
	if err := remote.WriteIndex(parseRef(t, there), idx); err != nil {
		t.Fatal(err)
	}
	m.pushed = true
	return there
}

// mirroredEmulator serves runwhp's pinned emulators from the mirror, as
// fetched from Docker Hub, their manifest kept as it is, and returns the
// RUNWHP_EMULATOR that names the mirror's repository.
func mirroredEmulator(t *testing.T) string {
	t.Helper()
	mirrored(t, alpine) // the mirror, started
	pin := emulator.Default
	m := mirrorRefOf(pin.Repository)
	m.Lock()
	defer m.Unlock()
	repo := mirror.host + "/" + strings.TrimPrefix(pin.Repository, "docker.io/")
	if m.pushed {
		return repo
	}
	// An OCI layout keeps the manifest as it came, and so its digest.
	dir := filepath.Join(e2eImages(t), strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(pin.Repository+"@"+pin.Digest))
	if _, err := os.Stat(filepath.Join(dir, "index.json")); err != nil {
		ref, err := pin.Reference()
		if err != nil {
			t.Fatal(err)
		}
		img, err := remote.Image(ref)
		if err != nil {
			t.Fatal(err)
		}
		tmp := dir + ".tmp"
		os.RemoveAll(tmp)
		p, err := layout.Write(tmp, empty.Index)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.AppendImage(img); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, dir); err != nil {
			t.Fatal(err)
		}
	}
	p, err := layout.FromPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := v1.NewHash(pin.Digest)
	if err != nil {
		t.Fatal(err)
	}
	img, err := p.Image(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(parseRef(t, repo+":"+pin.Tag), img); err != nil {
		t.Fatal(err)
	}
	m.pushed = true
	return repo
}

// platformStore is a store of the test's own whose runwhps fetch the
// emulators from the mirror.
func platformStore(t *testing.T) *ownStore {
	t.Helper()
	runwhp(t)
	setEnv(t, emulator.EnvVar, mirroredEmulator(t))
	return newOwnStore(t)
}

// platformOf is an image's platform, as image inspect gives it.
func (s *ownStore) platformOf(ref string) string {
	s.t.Helper()
	var out []struct{ Os, Architecture, Variant string }
	if err := json.Unmarshal([]byte(s.ok("image", "inspect", ref).stdout), &out); err != nil || len(out) != 1 {
		s.t.Fatalf("image inspect %s: %v", ref, err)
	}
	p := out[0].Os + "/" + out[0].Architecture
	if out[0].Variant != "" {
		p += "/" + out[0].Variant
	}
	return p
}

// TestPlatformRun runs images of other platforms: emulated arm64 and
// arm/v7, and 386, which the host runs natively; then an arm64 container's
// exec, as another user too, its healthcheck, and its restart, each in a
// guest that registers the emulators anew.
func TestPlatformRun(t *testing.T) {
	parallel(t)
	s := platformStore(t)
	ref := mirroredPlatforms(t, alpine)
	for _, c := range []struct{ platform, want string }{
		{"linux/arm64", "aarch64 aarch64"},
		{"linux/arm/v7", "armv7l armv7"},
		{"linux/386", "x86_64 x86"},
	} {
		r := s.ok(runArgs("--platform", c.platform, ref, "sh", "-c", "echo $(uname -m) $(cat /etc/apk/arch)")...)
		if got := strings.TrimSpace(r.stdout); got != c.want {
			t.Errorf("--platform %s: %q, want %q", c.platform, got, c.want)
		}
	}
	if got := s.ok(runArgs("--platform", "linux/arm64", "--user", "65534", ref, "id", "-u")...).stdout; got != "65534\n" {
		t.Errorf("as nobody: %q", got)
	}

	s.ok(append([]string{"run", "-d", "--name", "arm"}, withFlags([]string{"--platform", "linux/arm64",
		"--health-cmd", "uname -m | grep -qx aarch64", "--health-interval", "1s", "--health-start-period", "10s", "--health-start-interval", "200ms",
		ref, "sleep", "600"})...)...)
	if got := s.ok("exec", "arm", "uname", "-m").stdout; got != "aarch64\n" {
		t.Errorf("exec: %q", got)
	}
	if got := s.ok("exec", "-u", "nobody", "arm", "id", "-u").stdout; got != "65534\n" {
		t.Errorf("exec as nobody: %q", got)
	}
	s.waitHealth("arm", "healthy", 20*time.Second)
	s.ok("restart", "-t", "0", "arm")
	if got := s.ok("exec", "arm", "uname", "-m").stdout; got != "aarch64\n" {
		t.Errorf("exec after a restart: %q", got)
	}
}

// TestPlatformPull pulls platforms into one tag, as Docker's own store
// holds them: --platform moves the tag, a run without one warns of a
// platform the host does not run, --pull never refuses a tag of another
// platform, the default policy pulls the one asked, a platform the index
// lacks fails with Docker's words, and DOCKER_DEFAULT_PLATFORM stands
// for --platform.
func TestPlatformPull(t *testing.T) {
	parallel(t)
	s := platformStore(t)
	ref := mirroredPlatforms(t, alpine)
	amdID := configDigest(t, ref)
	s.ok("pull", ref)
	if id := s.imageID(ref); id != amdID {
		t.Errorf("pulled for the host: %s, want %s", id, amdID)
	}
	r := s.ok("pull", "--platform", "linux/arm64", ref)
	if got := s.platformOf(ref); got != "linux/arm64/v8" {
		t.Errorf("pull --platform linux/arm64: %s\n%s", got, r.stdout)
	}

	r = s.ok(runArgs(ref, "uname", "-m")...)
	if r.stdout != "aarch64\n" || !strings.Contains(r.stderr, "WARNING: The requested image's platform (linux/arm64/v8) does not match the detected host platform (linux/amd64") ||
		!strings.Contains(r.stderr, "and no specific platform was requested") {
		t.Errorf("a run of arm64's image without --platform:\n%s%s", r.stdout, r.stderr)
	}
	r = s.cli("", runArgs("--pull", "never", "--platform", "linux/amd64", ref, "true")...)
	if r.code != 125 || !strings.Contains(r.stderr, "does not match the specified platform (linux/amd64)") {
		t.Errorf("--pull never of another platform: exit %d\n%s", r.code, r.stderr)
	}
	if got := s.ok(runArgs("--platform", "linux/amd64", ref, "uname", "-m")...).stdout; got != "x86_64\n" || s.imageID(ref) != amdID {
		t.Errorf("--platform linux/amd64 of arm64's tag: %q, %s", got, s.imageID(ref))
	}
	r = s.cli("", "pull", "--platform", "linux/ppc64le", ref)
	if r.code == 0 || !strings.Contains(r.stderr, "no matching manifest for linux/ppc64le in the manifest list entries") {
		t.Errorf("a platform the index lacks: exit %d\n%s", r.code, r.stderr)
	}

	setEnv(t, "DOCKER_DEFAULT_PLATFORM", "linux/arm/v7")
	r = s.ok(runArgs(ref, "uname", "-m")...)
	if r.stdout != "armv7l\n" || strings.Contains(r.stderr, "WARNING") {
		t.Errorf("DOCKER_DEFAULT_PLATFORM=linux/arm/v7:\n%s%s", r.stdout, r.stderr)
	}
}

// TestPlatformImageIO keeps an arm64 image's platform through save and
// load, commit and push, and import --platform names one.
func TestPlatformImageIO(t *testing.T) {
	parallel(t)
	s := platformStore(t)
	ref := mirroredPlatforms(t, alpine)
	s.ok("pull", "--platform", "linux/arm64", ref)
	id := s.imageID(ref)

	f := filepath.Join(t.TempDir(), "arm.tar")
	s.ok("save", "-o", f, ref)
	other := newOwnStore(t)
	other.ok("load", "-i", f)
	if got := other.platformOf(ref); other.imageID(ref) != id || got != "linux/arm64/v8" {
		t.Errorf("loaded: %s, %s; want %s, linux/arm64/v8", other.imageID(ref), got, id)
	}

	s.ok(keepArgs("--name", "committer", "--platform", "linux/arm64", ref, "touch", "/committed")...)
	s.ok("commit", "committer", "committed:1")
	if got := s.platformOf("committed:1"); got != "linux/arm64/v8" {
		t.Errorf("committed: %s", got)
	}
	if got := s.ok(runArgs("--platform", "linux/arm64", "committed:1", "sh", "-c", "ls /committed && uname -m")...).stdout; got != "/committed\naarch64\n" {
		t.Errorf("the committed image: %q", got)
	}

	host, _ := countingRegistry(t)
	pushed := host + "/p48/arm:1"
	s.ok("tag", ref, pushed)
	s.ok("push", pushed)
	img, err := remote.Image(parseRef(t, pushed))
	if err != nil {
		t.Fatal(err)
	}
	if cf, err := img.ConfigFile(); err != nil || cf.Architecture != "arm64" {
		t.Errorf("pushed: %+v, %v", cf, err)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "hello", Mode: 0o644, Size: 2})
	tw.Write([]byte("hi"))
	tw.Close()
	tarFile := filepath.Join(t.TempDir(), "root.tar")
	os.WriteFile(tarFile, buf.Bytes(), 0o644)
	s.ok("import", "--platform", "linux/riscv64", tarFile, "imported:1")
	if got := s.platformOf("imported:1"); got != "linux/riscv64" {
		t.Errorf("import --platform linux/riscv64: %s", got)
	}
}

// TestPlatformMember runs arm64 containers in an amd64 container's
// network, twice, each registering its own platform's emulator in the
// other's guest.
func TestPlatformMember(t *testing.T) {
	parallel(t)
	s := platformStore(t)
	ref := mirroredPlatforms(t, alpine)
	s.ok(append([]string{"run", "-d", "--name", "host"}, withFlags([]string{mirrored(t, alpine), "nc", "-lk", "-p", "7000", "-e", "echo", "from-host"})...)...)
	for i := range 2 {
		r := s.ok(runArgs("--platform", "linux/arm64", "--network", "container:host", ref, "sh", "-c",
			"uname -m; for i in $(seq 100); do nc 127.0.0.1 7000 </dev/null && break; sleep 0.1; done")...)
		if r.stdout != "aarch64\nfrom-host\n" {
			t.Errorf("member %d: %q\n%s", i, r.stdout, r.stderr)
		}
	}
	if got := s.ok("exec", "host", "uname", "-m").stdout; got != "x86_64\n" {
		t.Errorf("the host container, after: %q", got)
	}
}

// platformDockerfile builds on base in a stage of the build's own platform
// and one of the target's.
func platformDockerfile(base string) string {
	return fmt.Sprintf(`FROM --platform=$BUILDPLATFORM %[1]s AS tools
RUN uname -m > /tools
FROM %[1]s
ARG TARGETPLATFORM TARGETARCH
COPY --from=tools /tools /tools
RUN echo "$TARGETPLATFORM $TARGETARCH $(uname -m) tools $(cat /tools)" > /m
CMD ["cat", "/m"]
`, base)
}

// TestBuildPlatform builds for arm64 with runwhp's builder: RUN steps
// under emulation, a stage on the build's own platform, the platform's
// arguments, the image's platform, and the user's amd64 tag of the base
// left as it was; builder prune -a removes the base it fetched. Two
// platforms are refused as buildx's docker driver refuses them, and
// compose's build.platforms builds its one.
func TestBuildPlatform(t *testing.T) {
	parallel(t)
	s := platformStore(t)
	ref := mirroredPlatforms(t, alpine)
	s.ok("pull", ref)
	amdID := s.imageID(ref)
	df := platformDockerfile(ref)
	dir := buildDir(t, map[string]string{"Dockerfile": df})

	s.ok("build", "--platform", "linux/arm64", "-t", "built:arm", dir)
	if got := s.ok(runArgs("--platform", "linux/arm64", "built:arm")...).stdout; got != "linux/arm64 arm64 aarch64 tools x86_64\n" {
		t.Errorf("built: %q", got)
	}
	if got := s.platformOf("built:arm"); got != "linux/arm64" {
		t.Errorf("the image's platform: %s", got)
	}
	if id := s.imageID(ref); id != amdID {
		t.Errorf("the build moved the base's tag to %s", id)
	}
	if out := s.ok("images").stdout; strings.Contains(out, "<none>") {
		t.Errorf("images lists the build's base:\n%s", out)
	}
	if bases, _ := filepath.Glob(filepath.Join(s.root, "bases", "*.json")); len(bases) != 1 {
		t.Errorf("base records: %q", bases)
	}
	s.ok("builder", "prune", "-a", "-f")
	if bases, _ := filepath.Glob(filepath.Join(s.root, "bases", "*.json")); len(bases) != 0 {
		t.Errorf("base records after builder prune -a: %q", bases)
	}

	r := s.cli("", "build", "--platform", "linux/amd64,linux/arm64", dir)
	if r.code != 1 || !strings.Contains(r.stderr, "Multi-platform build is not supported for the docker driver.") {
		t.Errorf("two platforms: exit %d\n%s", r.code, r.stderr)
	}

	p := newComposeProject(t, s, map[string]string{
		"compose.yaml": "services:\n  app:\n    image: built:compose\n    build: {context: ., platforms: [linux/arm/v7]}\n",
		"Dockerfile":   df,
	})
	p.ok("build")
	if got := s.platformOf("built:compose"); got != "linux/arm/v7" {
		t.Errorf("compose's build.platforms [linux/arm/v7]: %s", got)
	}
}

// TestComposePlatform runs a service of platform: linux/arm64 beside a
// native one; up pulls the service's platform over the tag's.
func TestComposePlatform(t *testing.T) {
	parallel(t)
	s := platformStore(t)
	ref := mirroredPlatforms(t, alpine)
	s.ok("pull", ref)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": fmt.Sprintf(`name: plat
services:
  arm:
    image: %s
    platform: linux/arm64
    command: ["uname", "-m"]
  native:
    image: %s
    command: ["uname", "-m"]
`, ref, mirrored(t, alpine))})
	r := p.ok("up")
	if !strings.Contains(r.stdout, "aarch64") || !strings.Contains(r.stdout, "x86_64") {
		t.Errorf("up:\n%s%s", r.stdout, r.stderr)
	}
	if got := s.platformOf(ref); got != "linux/arm64/v8" {
		t.Errorf("the tag after up: %s", got)
	}
}

// TestDockerPlatform asks for platforms through the docker CLI: run, pull
// and create --platform, the warning, the API's 404 on a tag of another
// platform, after which the CLI pulls, and a platform the index lacks.
func TestDockerPlatform(t *testing.T) {
	parallel(t)
	runwhp(t)
	setEnv(t, emulator.EnvVar, mirroredEmulator(t))
	d := newDockerAPI(t)
	ref := mirroredPlatforms(t, alpine)
	if out := d.dok("run", "--rm", "--platform", "linux/arm64", ref, "uname", "-m"); out != "aarch64\n" {
		t.Errorf("run --platform linux/arm64: %q", out)
	}
	d.dok("pull", "--platform", "linux/arm/v7", ref)
	r := d.docker1("run", "--rm", ref, "uname", "-m")
	if r.stdout != "armv7l\n" || !strings.Contains(r.stderr, "WARNING: The requested image's platform (linux/arm/v7) does not match the detected host platform") {
		t.Errorf("run of arm/v7's tag:\n%s%s", r.stdout, r.stderr)
	}
	var info []struct{ Os, Architecture, Variant string }
	json.Unmarshal([]byte(d.dok("image", "inspect", ref)), &info)
	if len(info) != 1 || info[0].Os != "linux" || info[0].Architecture != "arm" || info[0].Variant != "v7" {
		t.Errorf("image inspect: %+v", info)
	}
	r = d.docker1("create", "--platform", "linux/386", ref, "cat", "/etc/apk/arch")
	if r.code != 0 {
		t.Fatalf("create --platform linux/386: exit %d\n%s", r.code, r.stderr)
	}
	if out := d.dok("start", "-a", strings.TrimSpace(r.stdout)); out != "x86\n" {
		t.Errorf("the 386 container: %q", out)
	}
	r = d.docker1("pull", "--platform", "linux/ppc64le", ref)
	if r.code == 0 || !strings.Contains(r.stderr, "no matching manifest for linux/ppc64le in the manifest list entries") {
		t.Errorf("a platform the index lacks: exit %d\n%s", r.code, r.stderr)
	}
}

// TestBuildxPlatform builds other platforms through buildx: the builder
// lists the emulated platforms, a FROM of runwhp's store resolves for the
// platform being built, an arm64 --load reaches the store, two platforms
// pushed make an index of both while the store keeps the host's, and
// buildx refuses a --load of two.
func TestBuildxPlatform(t *testing.T) {
	parallel(t)
	runwhp(t)
	setEnv(t, emulator.EnvVar, mirroredEmulator(t))
	d := buildxAPI(t)
	ref := mirroredPlatforms(t, alpine)
	// Bases by local tags only: the builder finds each in runwhp's store,
	// for the platform it resolves.
	for _, arch := range []string{"arm64", "amd64"} {
		d.dok("pull", "--platform", "linux/"+arch, ref)
		d.dok("tag", ref, "xbase:"+arch)
	}
	if ls := d.dok("buildx", "ls"); !strings.Contains(ls, "linux/arm64") || !strings.Contains(ls, "linux/arm (+2)") {
		t.Errorf("buildx ls:\n%s", ls)
	}
	dir := buildDir(t, map[string]string{"Dockerfile": "ARG TARGETARCH\nFROM xbase:$TARGETARCH\nARG TARGETPLATFORM\nRUN echo \"$TARGETPLATFORM $(uname -m)\" > /m\nCMD [\"cat\", \"/m\"]\n"})
	d.dok("buildx", "build", "--platform", "linux/arm64", "--load", "-t", "bx:arm", dir)
	if out := d.dok("run", "--rm", "--platform", "linux/arm64", "bx:arm"); out != "linux/arm64 aarch64\n" {
		t.Errorf("arm64 --load: %q", out)
	}

	reg := strings.Replace(mirror.host, "localhost", "host.docker.internal", 1)
	pushed := reg + "/p48x/m:1"
	r := d.docker1("buildx", "build", "--progress", "plain", "--platform", "linux/amd64,linux/arm64",
		"--output", "type=image,name="+pushed+",push=true,registry.insecure=true", dir)
	if r.code != 0 || !strings.Contains(r.stderr, "loading the image's linux/amd64, of linux/amd64, linux/arm64, into runwhp's store") {
		t.Errorf("amd64 and arm64 pushed: exit %d\n%s", r.code, r.stderr)
	}
	idx, err := remote.Index(parseRef(t, mirror.host+"/p48x/m:1"))
	if err != nil {
		t.Fatal(err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	var archs []string
	for _, m := range im.Manifests {
		if m.Platform != nil && m.Platform.OS == "linux" {
			archs = append(archs, m.Platform.Architecture)
		}
	}
	if slices.Sort(archs); !slices.Equal(archs, []string{"amd64", "arm64"}) {
		t.Errorf("the pushed index: %q", archs)
	}
	if out := d.dok("run", "--rm", pushed); out != "linux/amd64 x86_64\n" {
		t.Errorf("the store's image of the two: %q", out)
	}

	r = d.docker1("buildx", "build", "--platform", "linux/amd64,linux/arm64", "--load", dir)
	if r.code == 0 || !strings.Contains(r.stderr, "docker exporter does not currently support exporting manifest lists") {
		t.Errorf("a --load of two: exit %d\n%s", r.code, r.stderr)
	}
}
