//go:build windows

package e2e

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Testcontainers for Java and for Node against runwhp's Engine API, each
// running its suite from test/clients: RUNWHP_E2E_MAVEN names Maven's
// mvn.cmd, and RUNWHP_E2E_MAVEN_REPO, if set, the local repository it runs
// offline on; RUNWHP_E2E_TCNODE names the node_modules installed from
// test/clients/node's lockfile. Each needs RUNWHP_E2E_DOCKER too.

// The images the suites run, and those the libraries name themselves:
// Ryuk, sshd for exposeHostPorts, and Java's alpine for its start-up
// checks. Each test pulls them from the e2e mirror first, so that neither
// library pulls from Docker Hub.
var (
	tcImages     = []string{"nginx:alpine", "redis:7-alpine", "postgres:17-alpine", "mysql:8.4", "testcontainers/ryuk:0.14.0"}
	tcJavaImages = append([]string{"apache/kafka-native:4.4.0", "testcontainers/sshd:1.3.0", "alpine:3.17"}, tcImages...)
	tcNodeImages = append([]string{"confluentinc/cp-kafka:8.4.1", "testcontainers/sshd:1.4.0"}, tcImages...)
)

// TestTestcontainersJava runs Testcontainers for Java's suite with Maven,
// found through DOCKER_HOST, with Ryuk on: the core, the PostgreSQL, MySQL
// and Kafka modules, and Redis, and on runwhp's own kernel the k3s module;
// then Ryuk removes what it left.
func TestTestcontainersJava(t *testing.T) {
	parallel(t)
	mvn := os.Getenv("RUNWHP_E2E_MAVEN")
	if mvn == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_MAVEN to Maven's mvn.cmd to run Testcontainers for Java")
	}
	images, env := tcJavaImages, []string{"TESTCONTAINERS_RYUK_DISABLED=false"}
	if otherKernel() {
		bigMemory(t, 3) // about 2.8 GiB at most, the JVMs on the host included
	} else {
		bigMemory(t, 4) // and k3s's server
		images, env = append(append([]string{}, images...), k3sImage), append(env, "RUNWHP_E2E_K3S=1")
	}
	d := clientsAPI(t, images...)
	// A copy of its own, as Maven builds in the project's directory.
	src, _ := filepath.Abs(filepath.Join("..", "clients", "java"))
	dir := filepath.Join(t.TempDir(), "java")
	copyTree(t, src, dir, "target")
	// tc.home is the tests' user.home, where Testcontainers writes.
	args := []string{"-B", "-ntp", "-Dtc.home=" + t.TempDir()}
	if repo := os.Getenv("RUNWHP_E2E_MAVEN_REPO"); repo != "" {
		args = append(args, "-o", "-Dmaven.repo.local="+repo)
	}
	r := d.run(dir, env, mvn, append(args, "test")...)
	if r.code != 0 {
		t.Errorf("mvn test in test/clients/java: exit %d\n%s\n%s", r.code, lastLines(r.stdout, 200), r.stderr)
	} else {
		t.Logf("%s", linesWith(r.stdout, "runwhp-timing:", "runwhp-slow:", "Tests run:"))
	}
	d.testcontainersReaped()
}

// TestTestcontainersNode runs Testcontainers for Node's suite, with Ryuk
// on: the core, and the PostgreSQL, MySQL, Kafka and Redis modules; then
// Ryuk removes what it left. Node's library reaches only docker_engine,
// which the test's API serves too: the test runs alone, as those that
// touch Docker's own pipe do, which also keeps its 2.8 GiB at most of the
// host's memory away from the parallel tests'.
func TestTestcontainersNode(t *testing.T) {
	runwhp(t)
	modules := os.Getenv("RUNWHP_E2E_TCNODE")
	if modules == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_TCNODE to the node_modules test/clients/node's lockfile installs, to run Testcontainers for Node")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	if pipeServed(dockerEngine) {
		t.Skip("something on this machine serves docker_engine already")
	}
	d := newDockerAPI(t, "--docker-engine")
	for _, ref := range append([]string{alpine}, tcNodeImages...) {
		d.image(ref)
	}
	dir, _ := filepath.Abs(filepath.Join("..", "clients", "node"))
	cmd := exec.Command(node, "--test", "--test-concurrency=1")
	cmd.Dir = dir
	// No DOCKER_HOST, which it cannot parse, and a home of its own.
	cmd.Env = append(envWithout(d.env(), "DOCKER_HOST", "DOCKER_CONTEXT", "USERPROFILE", "NODE_PATH"),
		"NODE_PATH="+modules, "USERPROFILE="+t.TempDir(), "TESTCONTAINERS_RYUK_DISABLED=false")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Errorf("node --test in test/clients/node: %v\n%s\n%s", err, lastLines(stdout.String(), 200), stderr.String())
	} else {
		t.Logf("%s", linesWith(stdout.String(), "runwhp-timing:", "ℹ pass", "ℹ fail", "# pass", "# fail"))
	}
	d.testcontainersReaped()
}

// testcontainersReaped waits for Ryuk to remove, once its client is gone,
// every container, its own included, every volume, and the networks and
// images Testcontainers labelled.
func (d *dockerAPI) testcontainersReaped() {
	d.t.Helper()
	label := "label=org.testcontainers"
	left := func() string {
		return d.dok("ps", "-a", "--format", "container {{.Names}} {{.Image}} {{.Status}}") +
			d.dok("volume", "ls", "--format", "volume {{.Name}}") +
			d.dok("network", "ls", "--filter", label, "--format", "network {{.Name}}") +
			d.dok("images", "--filter", label, "--format", "image {{.Repository}}:{{.Tag}} {{.ID}}")
	}
	// Ryuk waits 10 s for its client to come back before it removes them.
	start := time.Now()
	for s := left(); s != ""; s = left() {
		if time.Since(start) > time.Minute {
			d.t.Errorf("left %v after the suite:\n%s", time.Since(start).Round(time.Second), s)
			return
		}
		time.Sleep(time.Second)
	}
	d.t.Logf("Ryuk removed everything in %v", time.Since(start).Round(time.Second))
}

// copyTree copies the files under src to dst, but for those in the
// directories named skip.
func copyTree(t *testing.T, src, dst string, skip ...string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if e.IsDir() {
			for _, s := range skip {
				if e.Name() == s && path != src {
					return filepath.SkipDir
				}
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// envWithout is env but for the variables named.
func envWithout(env []string, names ...string) []string {
	var out []string
outer:
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		for _, n := range names {
			if strings.EqualFold(k, n) {
				continue outer
			}
		}
		out = append(out, kv)
	}
	return out
}

// linesWith is the lines of s that contain any of subs.
func linesWith(s string, subs ...string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		for _, sub := range subs {
			if strings.Contains(line, sub) {
				out = append(out, strings.TrimRight(line, "\r"))
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
