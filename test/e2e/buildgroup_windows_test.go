//go:build windows

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The tests here check iteration 57's builds at once: compose's services,
// and cache mounts several builds have.

// build starts a build of the Dockerfile on the store, in the background.
func (s *ownStore) build(dockerfile string, args ...string) *bgCommand {
	s.t.Helper()
	cmd := command(s.t, append(append([]string{"build"}, args...), buildDir(s.t, map[string]string{"Dockerfile": dockerfile}))...)
	cmd.Env = append(cmd.Env, "RUNWHP_ROOT="+s.root)
	return startBackground(s.t, cmd)
}

// exited waits for a background command to end, and gives its exit code.
func (b *bgCommand) exited(d time.Duration) int {
	b.t.Helper()
	select {
	case <-b.done:
		return exitCode(b.err)
	case <-time.After(d):
		b.t.Fatalf("still running after %v\n%s", d, b.stderr.String())
	}
	return -1
}

// TestBuildCacheMountProcesses has two builds, each a process, mount one
// cache at once: the second waits for the first, says so, and finds what it
// wrote; Ctrl+C ends such a wait. A sharing=private mount does not wait.
func TestBuildCacheMountProcesses(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	from := "FROM " + mirrored(t, alpine) + "\n"
	s.ok("pull", mirrored(t, alpine))

	first := s.build(from + "RUN --mount=type=cache,id=dl,target=/c echo ready; sleep 3; echo first >> /c/log\n")
	first.waitOutput(" ready\n", time.Minute)
	second := s.build(from+"RUN --mount=type=cache,id=dl,target=/c,sharing=locked echo second >> /c/log; cat /c/log > /log\n", "-t", "second")
	second.waitOutput("waiting for cache mount dl, in use by another step", time.Minute)
	if code := first.exited(time.Minute); code != 0 {
		t.Fatalf("the first build: %d\n%s", code, first.stderr.String())
	}
	if code := second.exited(time.Minute); code != 0 {
		t.Fatalf("the second build: %d\n%s", code, second.stderr.String())
	}
	if got := s.ok("run", "--rm", "second", "cat", "/log").stdout; got != "first\nsecond\n" {
		t.Errorf("the cache as the second build found it: %q", got)
	}

	// One that holds the cache for as long as the test needs it.
	holder := s.build(from + "RUN --mount=type=cache,id=dl,target=/c echo ready; sleep 300\n")
	holder.waitOutput(" ready\n", time.Minute)
	waiter := s.build(from + "RUN --mount=type=cache,id=dl,target=/c echo third\n")
	waiter.waitOutput("waiting for cache mount dl", time.Minute)
	if code := waiter.interrupt(); code != 130 {
		t.Errorf("Ctrl+C while waiting: exit %d\n%s", code, waiter.stderr.String())
	}
	private := s.build(from + "RUN --mount=type=cache,id=dl,target=/c,sharing=private ls /c | wc -l\n")
	if code := private.exited(time.Minute); code != 0 || strings.Contains(private.stderr.String(), "waiting") {
		t.Errorf("sharing=private while the cache is in use: %d\n%s", code, private.stderr.String())
	}
	if code := holder.interrupt(); code != 130 {
		t.Errorf("the holder: exit %d\n%s", code, holder.stderr.String())
	}
}

// TestBuildSyntax builds with the frontend runwhp has, whatever its tag or
// registry, and refuses another before it pulls anything.
func TestBuildSyntax(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	rest := "\nFROM " + mirrored(t, alpine) + "\nRUN <<E\necho hi > /f\nE\n"
	s.ok("build", "-t", "syn", buildDir(t, map[string]string{"Dockerfile": "# syntax=mirror.example/docker/dockerfile:1.7-labs" + rest}))
	if got := s.ok("run", "--rm", "syn", "cat", "/f").stdout; got != "hi\n" {
		t.Errorf("the image's file: %q", got)
	}
	r := newOwnStore(t).cli("", "build", buildDir(t, map[string]string{"Dockerfile": "# syntax=example.invalid/devthefuture/dockerfile-x" + rest}))
	if r.code != 1 || !strings.Contains(r.stderr, "example.invalid/devthefuture/dockerfile-x") || !strings.Contains(r.stderr, "docker buildx") || strings.Contains(r.stderr, "[1/") {
		t.Errorf("another frontend: %d\n%s", r.code, r.stderr)
	}
}

// TestComposeBuildParallel builds a project's services at once: two whose
// RUNs overlap, and whose common stage runs once; and one FROM another's
// image, on a store without it, with nothing but the Dockerfile to say so.
// One that fails ends the others.
func TestComposeBuildParallel(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	common := fmt.Sprintf("FROM %s AS common\nRUN head -c 16 /dev/urandom | md5sum > /id\n", mirrored(t, alpine))
	service := common + "FROM common\nARG WHO\nRUN echo $WHO starts; sleep 3; echo $WHO > /who\n"
	p := newComposeProject(t, s, map[string]string{
		"compose.yaml": `services:
  child:
    build: {context: child}
  a:
    build: {context: ., args: {WHO: a}}
  b:
    build: {context: ., args: {WHO: b}}
`,
		"Dockerfile":       service,
		"child/Dockerfile": "FROM proj-a\nRUN cat /who /who > /twice\n",
	})
	r := p.ok("build")
	out := r.stdout + r.stderr
	start := func(who string) int { return strings.Index(out, " "+who+" starts\n") }
	done := func(who string) int {
		i := start(who)
		if i < 0 {
			t.Fatalf("%s's RUN did not run:\n%s", who, out)
		}
		line := out[strings.LastIndex(out[:i], "\n")+1 : i]
		n, _, _ := strings.Cut(line, " ")
		return strings.Index(out, n+" DONE")
	}
	if start("a") > done("b") || start("b") > done("a") {
		t.Errorf("a's RUN and b's did not run at once:\n%s", out)
	}
	for _, want := range []string{"[a common 2/2] RUN", "[b stage-1 1/1] RUN", "[child 2/2] RUN", "[a] exporting to image", " Image proj-child  Built"} {
		if !strings.Contains(strings.ReplaceAll(out, "Image proj-child Built", "Image proj-child  Built"), want) {
			t.Errorf("no %q in the output:\n%s", want, out)
		}
	}
	ids := map[string]string{}
	for _, img := range []string{"proj-a", "proj-b", "proj-child"} {
		ids[img] = s.ok("run", "--rm", img, "cat", "/id").stdout
	}
	if len(ids["proj-a"]) < 32 || ids["proj-a"] != ids["proj-b"] || ids["proj-a"] != ids["proj-child"] {
		t.Errorf("the common stage ran more than once: %q", ids)
	}
	if got := s.ok("run", "--rm", "proj-child", "cat", "/twice").stdout; got != "a\na\n" {
		t.Errorf("the child's file: %q", got)
	}

	// The one that fails is the one reported, and the other stops.
	projectFile(t, p.dir, "compose.yaml", "services:\n  slow:\n    build: {context: slow}\n  bad:\n    build: {context: bad}\n")
	projectFile(t, p.dir, "slow/Dockerfile", "FROM proj-a\nRUN echo going; sleep 300\n")
	projectFile(t, p.dir, "bad/Dockerfile", "FROM proj-a\nRUN sleep 2; exit 7\n")
	begun := time.Now()
	r = p.run("build")
	if out := r.stdout + r.stderr; r.code != 1 || !strings.Contains(out, "building proj-bad: ") || !strings.Contains(out, "exit code: 7") || strings.Contains(out, "building proj-slow: ") {
		t.Errorf("one build failing: %d\n%s", r.code, out)
	}
	if d := time.Since(begun); d > 2*time.Minute {
		t.Errorf("the other build went on: %v", d)
	}
}
