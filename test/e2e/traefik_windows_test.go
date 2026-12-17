//go:build windows

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Traefik's Docker provider, in a container that reaches the API through
// Docker's socket: it routes to the containers labelled for it as they
// start, stop and turn healthy.

const (
	traefikImage = "traefik:v3.8.2"
	whoamiImage  = "traefik/whoami:v1.12.0"
)

// whoamiLabels route Host(`w.localhost`) through Traefik to a whoami, every
// replica in one service.
var whoamiLabels = []string{
	"--label", "traefik.enable=true",
	"--label", "traefik.http.routers.w.rule=Host(`w.localhost`)",
	"--label", "traefik.http.routers.w.service=w",
	"--label", "traefik.http.services.w.loadbalancer.server.port=80",
}

// TestTraefik runs Traefik with the docker CLI: it routes to a whoami once
// it starts, spreads requests over two, drops one that stops, and skips a
// container until its health check passes, and once it fails.
func TestTraefik(t *testing.T) {
	parallel(t)
	d := clientsAPI(t, traefikImage, whoamiImage, "nginx:alpine")
	port := freePort(t)
	d.dok("network", "create", "tr")
	whoami := func(name string) string {
		d.dok(append(append([]string{"run", "-d", "--name", name, "--network", "tr"}, whoamiLabels...), whoamiImage)...)
		return strings.TrimSpace(d.dok("inspect", "-f", "{{.Config.Hostname}}", name))
	}
	// The first whoami runs before Traefik: Traefik lists the containers,
	// skipping those not running, before it follows events, and so never
	// routes to one that starts in between, with Docker as with runwhp.
	w1 := whoami("w1")
	d.dok("run", "-d", "--name", "traefik", "--network", "tr", "-p", "127.0.0.1:"+port+":80",
		"-v", "//var/run/docker.sock:/var/run/docker.sock", traefikImage,
		"--providers.docker=true", "--providers.docker.exposedbydefault=false",
		"--providers.docker.network=tr", "--entrypoints.web.address=:80", "--log.level=DEBUG")
	tr := newTraefikClient(t, "127.0.0.1:"+port, func() string {
		logs := d.docker1("logs", "-t", "traefik")
		return d.docker1("ps", "-a").stdout + logs.stdout + logs.stderr + d.apiLog()
	})
	tr.waitRoutes("w.localhost", w1)
	w2 := whoami("w2")
	tr.waitRoutes("w.localhost", w1, w2)
	d.dok("stop", "-t", "0", "w1")
	tr.waitRoutes("w.localhost", w2)

	d.dok("run", "-d", "--name", "hc", "--network", "tr",
		"--label", "traefik.enable=true",
		"--label", "traefik.http.routers.h.rule=Host(`h.localhost`)",
		"--label", "traefik.http.services.h.loadbalancer.server.port=80",
		"--health-cmd", "test -f /tmp/ok", "--health-interval", "300ms", "--health-start-period", "0s", "--health-retries", "1",
		"nginx:alpine")
	waitFor(t, 20*time.Second, func() bool {
		return strings.TrimSpace(d.dok("inspect", "-f", "{{.State.Health.Status}}", "hc")) == "unhealthy"
	})
	// Traefik takes 2 s between one configuration and the next: give it
	// the time to route to h, as it must not.
	time.Sleep(3 * time.Second)
	if got := tr.sample("h.localhost", 5); !answeredBy(got, "HTTP 404") {
		t.Errorf("an unhealthy container's route: %v", got)
	}
	d.dok("exec", "hc", "touch", "/tmp/ok")
	tr.waitRoutes("h.localhost", "HTTP 200")
	d.dok("exec", "hc", "rm", "/tmp/ok")
	tr.waitRoutes("h.localhost", "HTTP 404")
}

// traefikCompose is Traefik and a whoami as a compose project, Traefik
// published on the port it is formatted with. Traefik starts after the
// whoami, as in TestTraefik, which it would otherwise miss if the whoami
// started after Traefik listed the containers but before it followed
// events.
const traefikCompose = `services:
  traefik:
    image: ` + traefikImage + `
    command:
      - --providers.docker=true
      - --providers.docker.exposedbydefault=false
      - --entrypoints.web.address=:80
      - --log.level=DEBUG
    depends_on: [whoami]
    ports:
      - "127.0.0.1:%s:80"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
  whoami:
    image: ` + whoamiImage + `
    labels:
      traefik.enable: "true"
      traefik.http.routers.w.rule: Host(` + "`w.localhost`" + `)
      traefik.http.services.w.loadbalancer.server.port: "80"
`

// TestTraefikCompose runs Traefik and a whoami as a compose project, then
// scales the whoami to three and back to one, Traefik routing to each:
// with runwhp's compose, whose containers reach the store's API through
// the socket, and with Docker Compose through the test's API.
func TestTraefikCompose(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	setEnv(t, "DOCKER_CONFIG", t.TempDir()) // where start writes its context
	s.ok("docker-api", "start")
	t.Cleanup(func() { s.cli("", "docker-api", "stop") })
	for _, ref := range []string{traefikImage, whoamiImage} {
		there := mirrored(t, ref)
		s.ok("pull", there)
		s.ok("tag", there, ref)
	}
	port := freePort(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": fmt.Sprintf(traefikCompose, port)})
	tr := newTraefikClient(t, "127.0.0.1:"+port, func() string {
		logs := p.run("logs", "-t", "traefik")
		return p.run("ps", "-a").stdout + logs.stdout + logs.stderr +
			s.cli("", "state", "proj-traefik-1").stdout + s.cli("", "state", "proj-whoami-1").stdout + s.apiLog()
	})
	p.ok("up", "-d")
	tr.waitReplicas("w.localhost", 1)
	p.ok("up", "-d", "--scale", "whoami=3")
	tr.waitReplicas("w.localhost", 3)
	p.ok("up", "-d", "--scale", "whoami=1")
	tr.waitReplicas("w.localhost", 1)

	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		return
	}
	d := clientsAPI(t, traefikImage, whoamiImage)
	installComposePlugin(t, d, plugin)
	port = freePort(t)
	dir := buildDir(t, map[string]string{"compose.yaml": fmt.Sprintf(traefikCompose, port)})
	compose := func(args ...string) {
		t.Helper()
		if r := d.run(dir, nil, d.docker, append([]string{"compose", "-p", "tr"}, args...)...); r.code != 0 {
			t.Fatalf("docker compose %s: exit %d\n%s\n%s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
		}
	}
	t.Cleanup(func() { d.run(dir, nil, d.docker, "compose", "-p", "tr", "down", "-t", "0") })
	tr = newTraefikClient(t, "127.0.0.1:"+port, func() string {
		ps := d.run(dir, nil, d.docker, "compose", "-p", "tr", "ps", "-a")
		logs := d.run(dir, nil, d.docker, "compose", "-p", "tr", "logs", "-t", "traefik")
		started := d.docker1("inspect", "-f", "{{.Name}} {{.State.StartedAt}}", "tr-traefik-1", "tr-whoami-1")
		return ps.stdout + ps.stderr + logs.stdout + logs.stderr + started.stdout + d.apiLog()
	})
	compose("up", "-d")
	tr.waitReplicas("w.localhost", 1)
	compose("up", "-d", "--scale", "whoami=3")
	tr.waitReplicas("w.localhost", 3)
	compose("up", "-d", "--scale", "whoami=1")
	tr.waitReplicas("w.localhost", 1)
}

// apiLog is the store's API server's log.
func (s *ownStore) apiLog() string {
	data, _ := os.ReadFile(filepath.Join(s.root, "docker-api", "server.log"))
	return string(data)
}

// traefikClient asks Traefik for a host, on connections it keeps, as a
// browser would: a new connection for each request runs into Windows'
// TIME-WAIT on the published port after a few thousand.
type traefikClient struct {
	t       *testing.T
	url     string
	c       *http.Client
	lastErr error         // the last request's error
	state   func() string // what a failure prints of Traefik's containers
	routed  bool          // whether a wait has ended well yet
}

func newTraefikClient(t *testing.T, addr string, state func() string) *traefikClient {
	return &traefikClient{t: t, url: "http://" + addr + "/", state: state, c: &http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: 4},
	}}
}

var whoamiHostname = regexp.MustCompile(`(?m)^Hostname: (\S+)`)

// sample asks for host n times, and counts the answers: the whoami's
// hostname that answered, "HTTP" and the status code of any other answer,
// or "error". A whoami's hostname is its container's short ID, which can
// be all digits, as 333631390334 was once: a bare status code would read
// as one.
func (tr *traefikClient) sample(host string, n int) map[string]int {
	got := map[string]int{}
	for range n {
		req, _ := http.NewRequest(http.MethodGet, tr.url, nil)
		req.Host = host
		resp, err := tr.c.Do(req)
		if err != nil {
			got["error"]++
			tr.lastErr = err
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if m := whoamiHostname.FindSubmatch(body); resp.StatusCode == http.StatusOK && m != nil {
			got[string(m[1])]++
		} else {
			got["HTTP "+strconv.Itoa(resp.StatusCode)]++
		}
	}
	return got
}

// waitRoutes waits for host's answers to be want's alone, each of them in a
// sample.
func (tr *traefikClient) waitRoutes(host string, want ...string) {
	tr.t.Helper()
	tr.wait(host, fmt.Sprint(want), func(got map[string]int) bool { return answeredBy(got, want...) })
}

// waitReplicas waits for host's answers to come from n whoamis, and
// nothing else.
func (tr *traefikClient) waitReplicas(host string, n int) {
	tr.t.Helper()
	tr.wait(host, fmt.Sprintf("%d whoamis", n), func(got map[string]int) bool {
		for k := range got {
			if strings.HasPrefix(k, "HTTP ") || k == "error" {
				return false
			}
		}
		return len(got) == n
	})
}

func (tr *traefikClient) wait(host, what string, ok func(map[string]int) bool) {
	tr.t.Helper()
	// 60 s for Traefik to start, under the e2e's load, and 20 s for each
	// change after: it applies one configuration in 2 s at most.
	limit := 20 * time.Second
	if !tr.routed {
		limit = time.Minute
	}
	var got map[string]int
	start := time.Now()
	for deadline := start.Add(limit); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		// Enough for Traefik's round robin to reach three replicas each.
		if got = tr.sample(host, 12); ok(got) {
			tr.routed = true
			return
		}
	}
	tr.t.Fatalf("Traefik's answers for %s: %v after %v, want %s; the last error: %v\n%s",
		host, got, time.Since(start).Round(time.Millisecond), what, tr.lastErr, tr.state())
}

// answeredBy tells whether got's answers are want's, no more and no fewer.
func answeredBy(got map[string]int, want ...string) bool {
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want = slices.Clone(want)
	slices.Sort(want)
	return slices.Equal(keys, slices.Compact(want))
}
