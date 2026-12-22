//go:build windows

package e2e

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
)

// The tests here check iteration 57's build caches kept outside the store:
// each builds on one store, and again on another that has nothing.

// cacheRegistry is a registry of a test's own that counts the blobs sent
// to it and fetched from it.
type cacheRegistry struct {
	host          string
	sent, fetched atomic.Int32
}

func newCacheRegistry(t *testing.T) *cacheRegistry {
	t.Helper()
	c := &cacheRegistry{}
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/blobs/uploads"):
			c.sent.Add(1)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/"):
			c.fetched.Add(1)
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c.host = strings.TrimPrefix(srv.URL, "http://")
	return c
}

// cachedContext is a build of two stages, the first on an image of its
// own, which the target is not made of.
func cachedContext(t *testing.T) string {
	t.Helper()
	return buildDir(t, map[string]string{"src.txt": "source\n", "Dockerfile": fmt.Sprintf(`FROM %s AS tools
RUN head -c 16 /dev/urandom | md5sum > /dep
COPY src.txt /src.txt
RUN cat /src.txt /dep > /out
FROM %s
RUN echo certs > /certs
COPY --from=tools /out /app
RUN date +%%s%%N > /when
`, mirrored(t, busybox), mirrored(t, alpine))})
}

// steps lists a build's RUN and COPY steps, each with how it ended: CACHED
// or DONE.
func steps(progress string) map[string]string {
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^(#\d+) \[(?:\S+ )*?\s*\d+/\d+\] ((?:RUN|COPY).*?)\r?$`).FindAllStringSubmatch(progress, -1) {
		end := "?"
		if e := regexp.MustCompile(`(?m)^` + m[1] + ` (CACHED|DONE|ERROR|CANCELED)`).FindStringSubmatch(progress); e != nil {
			end = e[1]
		}
		out[m[2]] = end
	}
	return out
}

// allCached fails the test unless every step of the build was.
func allCached(t *testing.T, r result, n int) {
	t.Helper()
	got := steps(r.stderr)
	if len(got) != n {
		t.Errorf("%d steps, want %d: %v\n%s", len(got), n, got, r.stderr)
	}
	for s, end := range got {
		if end != "CACHED" {
			t.Errorf("%s: %s", s, end)
		}
	}
	if t.Failed() {
		t.Log(r.stderr)
	}
}

// TestBuildCacheRegistry exports a build's whole cache to a registry and
// builds elsewhere with it: no step runs, the image is the same, and only
// its own layers are fetched, not those of the other stage, or of its base.
// Exported again, nothing is sent.
func TestBuildCacheRegistry(t *testing.T) {
	parallel(t)
	reg := newCacheRegistry(t)
	ref := reg.host + "/team/cache:main"
	dir := cachedContext(t)
	near := newOwnStore(t)
	r := near.ok("build", "-t", "app", "--cache-to", "type=registry,mode=max,ref="+ref, dir)
	if !strings.Contains(r.stderr, "exporting cache to registry") || reg.sent.Load() != 7 { // six layers and the configuration
		t.Errorf("%d blobs sent\n%s", reg.sent.Load(), r.stderr)
	}
	reg.sent.Store(0)
	if r := near.ok("build", "-t", "app", "--cache-to", "type=registry,mode=max,ref="+ref, dir); reg.sent.Load() != 0 {
		t.Errorf("exported again, %d blobs were sent\n%s", reg.sent.Load(), r.stderr)
	}

	far := newOwnStore(t)
	reg.fetched.Store(0)
	r = far.ok("build", "-t", "app", "--cache-from", ref, "--cache-to", "type=registry,mode=max,ref="+ref, cachedCopy(t, dir))
	allCached(t, r, 6)
	if a, b := near.imageID("app"), far.imageID("app"); a != b {
		t.Errorf("the image is %s, want %s", b, a)
	}
	// The cache's configuration twice, read and then written over, and the
	// image's three layers.
	if n := reg.fetched.Load(); n != 5 || reg.sent.Load() != 0 {
		t.Errorf("%d blobs fetched, %d sent\n%s", n, reg.sent.Load(), r.stderr)
	}
	if images := far.ok("images").stdout; strings.Contains(images, "busybox") || !strings.Contains(images, "alpine") {
		t.Errorf("the images pulled:\n%s", images)
	}
	want := near.ok("run", "--rm", "app", "cat", "/app", "/when", "/certs").stdout
	if got := far.ok("run", "--rm", "app", "cat", "/app", "/when", "/certs").stdout; got != want || !strings.HasPrefix(got, "source\n") {
		t.Errorf("the image's files: %q, want %q", got, want)
	}

	// A step of the first stage changed: those before it are the cache's.
	changed := cachedCopy(t, dir)
	projectFile(t, changed, "src.txt", "changed\n")
	r = newOwnStore(t).ok("build", "--cache-from", ref, changed)
	got := steps(r.stderr)
	if got["RUN head -c 16 /dev/urandom | md5sum > /dep"] != "CACHED" || got["RUN echo certs > /certs"] != "CACHED" ||
		got["COPY src.txt /src.txt"] != "DONE" || got["COPY --from=tools /out /app"] != "DONE" || strings.Contains(r.stderr, "starting over") {
		t.Errorf("the steps after a change: %v\n%s", got, r.stderr)
	}

	// A cache there is not is passed over.
	r = near.ok("build", "--cache-from", reg.host+"/team/none:1", dir)
	if !strings.Contains(r.stderr, "importing cache manifest from "+reg.host+"/team/none:1") || !strings.Contains(r.stderr, "ERROR: the build goes on without this cache") {
		t.Errorf("a missing cache:\n%s", r.stderr)
	}
}

// cachedCopy is another directory with the files of cachedContext's.
func cachedCopy(t *testing.T, dir string) string {
	t.Helper()
	files := map[string]string{}
	for _, name := range []string{"Dockerfile", "src.txt"} {
		files[name] = readFile(t, filepath.Join(dir, name))
	}
	return buildDir(t, files)
}

// TestBuildCacheMin builds elsewhere with caches that hold the image's
// layers alone, in a directory and in the image itself: unchanged, nothing
// runs; with the last step changed, only that; with a step of the first
// stage changed, the build starts over to run the steps before it, whose
// layers the cache lacks.
func TestBuildCacheMin(t *testing.T) {
	parallel(t)
	near := newOwnStore(t)
	dir := cachedContext(t)
	reg := newCacheRegistry(t)
	image := reg.host + "/team/app:1"
	cache := filepath.Join(t.TempDir(), "cache")
	near.ok("build", "-t", image, "--cache-to", "type=inline", "--cache-to", "type=local,dest="+cache, dir)
	near.ok("push", image)
	id := near.imageID(image)
	for _, from := range []string{"type=local,src=" + cache, image} {
		far := newOwnStore(t)
		r := far.ok("build", "-t", "app", "--cache-from", from, "--cache-to", "type=inline", dir)
		allCached(t, r, 6)
		if got := far.imageID("app"); got != id {
			t.Errorf("from %s: the image is %s, want %s", from, got, id)
		}
	}

	last := cachedCopy(t, dir)
	projectFile(t, last, "Dockerfile", strings.Replace(readFile(t, filepath.Join(dir, "Dockerfile")), "RUN date", "RUN echo; date", 1))
	r := newOwnStore(t).ok("build", "--cache-from", "type=local,src="+cache, last)
	done := 0
	for _, end := range steps(r.stderr) {
		if end == "DONE" {
			done++
		}
	}
	if done != 1 || strings.Contains(r.stderr, "starting over") {
		t.Errorf("the last step changed, %d ran\n%s", done, r.stderr)
	}

	first := cachedCopy(t, dir)
	projectFile(t, first, "src.txt", "changed\n")
	far := newOwnStore(t)
	r = far.ok("build", "-t", "app", "--cache-from", "type=local,src="+cache, first)
	if !strings.Contains(r.stderr, "starting over") {
		t.Errorf("a step of the first stage changed:\n%s", r.stderr)
	}
	if got := far.ok("run", "--rm", "app", "cat", "/app", "/certs").stdout; !strings.HasPrefix(got, "changed\n") || !strings.HasSuffix(got, "certs\n") {
		t.Errorf("the image's files: %q", got)
	}
}

// TestBuildCacheCompose has compose write its services' caches to a
// directory of the project's, and read them on another store.
func TestBuildCacheCompose(t *testing.T) {
	parallel(t)
	near, far := newOwnStore(t), newOwnStore(t)
	files := map[string]string{
		"compose.yaml": `services:
  one:
    build: {context: ., cache_from: ["type=local,src=cache/one"], cache_to: ["type=local,dest=cache/one,mode=max"]}
  two:
    build: {context: ., target: tools, cache_from: ["type=local,src=cache/two"], cache_to: ["type=local,dest=cache/two,mode=max"]}
`,
	}
	dir := cachedContext(t)
	for _, name := range []string{"Dockerfile", "src.txt"} {
		files[name] = readFile(t, filepath.Join(dir, name))
	}
	p := newComposeProject(t, near, files)
	r := p.ok("build")
	if n := strings.Count(r.stdout+r.stderr, "exporting cache to client directory"); n != 2 {
		t.Errorf("%d caches exported, want 2:\n%s%s", n, r.stdout, r.stderr)
	}
	r = (&composeProject{far, p.dir}).ok("build")
	r.stderr += r.stdout
	for s, end := range steps(r.stderr) {
		if end != "CACHED" {
			t.Errorf("%s: %s", s, end)
		}
	}
	for _, img := range []string{"proj-one", "proj-two"} {
		if a, b := near.imageID(img), far.imageID(img); a != b {
			t.Errorf("%s is %s, want %s\n%s", img, b, a, r.stderr)
		}
	}
}

// TestDockerBuildCacheFrom has Docker's classic build read the inline cache
// of an image in a registry.
func TestDockerBuildCacheFrom(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	near := newOwnStore(t)
	reg := newCacheRegistry(t)
	image := reg.host + "/team/app:1"
	dir := cachedContext(t)
	near.ok("build", "-t", image, "--build-arg", "BUILDKIT_INLINE_CACHE=1", dir)
	near.ok("push", image)
	cmd := d.cmd(nil, "build", "--cache-from", image, "--build-arg", "BUILDKIT_INLINE_CACHE=1", "-t", "app", dir)
	cmd.Env = append(cmd.Env, "DOCKER_BUILDKIT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker build: %v\n%s", err, out)
	}
	allCached(t, result{stderr: string(out)}, 6)
	if a, b := near.imageID(image), d.imageID("app"); a != b {
		t.Errorf("the image is %s, want %s\n%s", b, a, out)
	}
}
