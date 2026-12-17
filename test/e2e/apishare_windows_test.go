//go:build windows

package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A container in another's network through Docker's Engine API and
// compose: --network container:NAME and network_mode service:NAME, which
// run the container in NAME's guest.

// served is a command serving what it says on port 80, with nc.
func served(what string) []string {
	return []string{"sh", "-c", "echo " + what + " > /s; exec nc -lk -p 80 -e cat /s"}
}

// askLocalhost asks port 80 on localhost, as a container in a server's
// network does, and prints nothing if nothing answers.
const askLocalhost = "nc localhost 80 </dev/null || true"

// eventually polls cond until it holds, for up to d, and reports whether
// it did.
func eventually(d time.Duration, cond func() bool) bool {
	for deadline := time.Now().Add(d); !cond(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// TestDockerNetworkContainer runs a container in another's network with the
// docker CLI, as Docker 29 would: it reaches the other's server on
// localhost, is refused what conflicts with sharing and network connect,
// stops with the other, and fails to start while the other does not run,
// with Docker's words, statuses and states.
func TestDockerNetworkContainer(t *testing.T) {
	parallel(t)
	d := clientsAPI(t)
	d.dok(append([]string{"run", "-d", "--name", "web", alpine}, served("served")...)...)
	webID := strings.TrimSpace(d.dok("inspect", "-f", "{{.Id}}", "web"))

	var got string
	eventually(30*time.Second, func() bool {
		got = d.docker1("run", "--rm", "--network", "container:web", alpine, "sh", "-c", askLocalhost).stdout
		return got == "served\n"
	})
	if got != "served\n" {
		t.Errorf("run --rm in web's network: %q", got)
	}
	d.dok("run", "-d", "--name", "side", "--network", "container:web", alpine, "sleep", "300")
	if got := d.dok("inspect", "-f", "{{.HostConfig.NetworkMode}} {{json .NetworkSettings.Networks}}", "side"); got != "container:"+webID+" {}\n" {
		t.Errorf("inspect side: %q", got)
	}
	if got := d.dok("exec", "side", "sh", "-c", askLocalhost); got != "served\n" {
		t.Errorf("exec in side: %q", got)
	}
	if r := d.docker1("create", "--network", "container:web", "-p", "1234:80", alpine, "true"); r.code == 0 ||
		!strings.Contains(r.stderr, "conflicting options: port publishing and the container type network mode") {
		t.Errorf("create with -p: %+v", r)
	}
	d.dok("network", "create", "e2eshn")
	if r := d.docker1("network", "connect", "e2eshn", "side"); r.code == 0 ||
		!strings.Contains(r.stderr, "container sharing network namespace with another container or host cannot be connected to any other network") {
		t.Errorf("network connect side: %+v", r)
	}

	// side stops with web, and cannot start again without it.
	d.dok("stop", "-t", "1", "web")
	stateOf := func(name string) string {
		return strings.TrimSpace(d.dok("inspect", "-f", "{{.State.Status}} {{.State.ExitCode}} {{.State.Error}}", name))
	}
	eventually(20*time.Second, func() bool { return strings.HasPrefix(stateOf("side"), "exited ") })
	down := "cannot join network namespace of a non running container: container web is exited"
	if got := stateOf("side"); got != "exited 137" {
		t.Errorf("side after web stopped: %q", got)
	}
	if r := d.docker1("restart", "-t", "1", "side"); r.code == 0 || !strings.Contains(r.stderr, "Cannot restart container side: "+down) {
		t.Errorf("restart side: %+v", r)
	}
	if got := stateOf("side"); got != "exited 137 "+down {
		t.Errorf("side after its restart failed: %q", got)
	}
	d.dok("create", "--name", "late", "--network", "container:web", alpine, "true")
	if r := d.docker1("start", "late"); r.code == 0 || !strings.Contains(r.stderr, down) || strings.Contains(r.stderr, "container "+strings.Fields(d.dok("inspect", "-f", "{{.Id}}", "late"))[0][:12]) {
		t.Errorf("start late: %+v", r)
	}
	if got := stateOf("late"); got != "created 128 "+down {
		t.Errorf("late after its start failed: %q", got)
	}

	// Its network's container gone: a server error, as Docker's.
	d.dok("create", "--name", "lost", "--network", "container:e2e-nosuch", alpine, "true")
	resp, err := d.client().Post("http://runwhp/v1.56/containers/lost/start", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var msg struct{ Message string }
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	json.Unmarshal(data, &msg)
	if gone := "joining network namespace of container: No such container: e2e-nosuch"; resp.StatusCode != http.StatusInternalServerError || msg.Message != gone {
		t.Errorf("start lost: %s %s", resp.Status, data)
	}
	// A --rm one is removed, as the docker CLI waits for.
	r := d.docker1("run", "--rm", "--label", "e2e=rmfail", "--network", "container:e2e-nosuch", alpine, "true")
	if r.code != 125 || !strings.Contains(r.stderr, "No such container: e2e-nosuch") {
		t.Errorf("run --rm in a missing container's network: %+v", r)
	}
	if left := d.dok("ps", "-aq", "--filter", "label=e2e=rmfail"); left != "" {
		t.Errorf("run --rm whose start failed left %q", left)
	}
}

// sidecarProject is web, serving its V on port 80, and side, in web's
// network, as compose files give sidecars.
func sidecarProject(image, v string) string {
	return `services:
  web:
    image: ` + image + `
    init: true
    command: ["sh", "-c", "echo web $$V > /s; exec nc -lk -p 80 -e cat /s"]
    environment: {V: "` + v + `"}
  side:
    image: ` + image + `
    init: true
    command: ["sleep", "1000"]
    network_mode: service:web
`
}

// TestDockerComposeSidecar runs a sidecar with Docker Compose through the
// API: up, web made again with its sidecar, restart, run, and down. As
// Docker Compose stops and starts web alone, the sidecar, which ends with
// web's guest, stays stopped.
func TestDockerComposeSidecar(t *testing.T) {
	parallel(t)
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	dir := buildDir(t, map[string]string{"compose.yaml": sidecarProject(alpine, "1")})
	compose := func(args ...string) result {
		t.Helper()
		r := d.run(dir, nil, d.docker, append([]string{"compose", "-p", "rws"}, args...)...)
		if r.code != 0 {
			t.Fatalf("docker compose %s: exit %d\n%s\n%s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
		}
		return r
	}
	t.Cleanup(func() { d.run(dir, nil, d.docker, "compose", "-p", "rws", "down", "-t", "0") })
	ask := func(want, when string) {
		t.Helper()
		var got string
		eventually(20*time.Second, func() bool {
			got = d.docker1("exec", "rws-side-1", "sh", "-c", askLocalhost).stdout
			return got == want
		})
		if got != want {
			t.Errorf("side asking localhost, %s: %q, want %q", when, got, want)
		}
	}
	idOf := func(name string) string { return strings.TrimSpace(d.dok("inspect", "-f", "{{.Id}}", name)) }

	compose("up", "-d")
	ask("web 1\n", "up")
	side := idOf("rws-side-1")
	if got := d.dok("inspect", "-f", "{{.HostConfig.NetworkMode}}", side); got != "container:"+idOf("rws-web-1")+"\n" {
		t.Errorf("side's network mode: %q", got)
	}
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(sidecarProject(alpine, "2")), 0o644)
	if r := compose("up", "-d"); !strings.Contains(r.stderr, "rws-side-1 Recreated") {
		t.Errorf("up with web changed:\n%s", r.stderr)
	}
	ask("web 2\n", "web made again")
	if idOf("rws-side-1") == side {
		t.Error("side was not made again with web")
	}
	compose("restart", "web")
	ask("web 2\n", "restart web")
	if r := compose("run", "--rm", "side", "sh", "-c", askLocalhost); r.stdout != "web 2\n" {
		t.Errorf("run side: %+v", r)
	}
	compose("stop", "web")
	compose("start", "web")
	if got := d.dok("inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", "rws-side-1"); got != "exited 137\n" {
		t.Errorf("side after Docker Compose stopped and started web alone: %q", got)
	}
	compose("down", "-t", "1")
	if left := d.dok("ps", "-aq"); left != "" {
		t.Errorf("down left %q", left)
	}
}

// TestComposeSidecar runs a sidecar with runwhp's compose: up, web made
// again with its sidecar, restart, stop and start of web, which take the
// sidecar with them, run, a sidecar without web, one of a container's
// network, and down.
func TestComposeSidecar(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	image := mirrored(t, alpine)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": "name: e2eside\n" + sidecarProject(image, "1")})
	ask := func(want, when string) {
		t.Helper()
		var got string
		eventually(20*time.Second, func() bool {
			got = p.run("exec", "-T", "side", "sh", "-c", askLocalhost).stdout
			return got == want
		})
		if got != want {
			t.Errorf("side asking localhost, %s: %q, want %q", when, got, want)
		}
	}
	p.ok("up", "-d")
	ask("web 1\n", "up")
	before := p.ids()
	var st struct {
		NetworkMode string `json:"networkMode"`
	}
	json.Unmarshal([]byte(s.ok("state", before["e2eside-side-1"]).stdout), &st)
	if before["e2eside-web-1"] == "" || !strings.HasPrefix(st.NetworkMode, "container:"+before["e2eside-web-1"]) {
		t.Errorf("side's network mode %q, web's ID %s", st.NetworkMode, before["e2eside-web-1"])
	}

	os.WriteFile(filepath.Join(p.dir, "compose.yaml"), []byte("name: e2eside\n"+sidecarProject(image, "2")), 0o644)
	r := p.ok("up", "-d")
	stopped, recreated := strings.Index(r.stderr, " Container e2eside-side-1 Stopped"), strings.Index(r.stderr, " Container e2eside-web-1 Recreate")
	if stopped < 0 || recreated < stopped || !strings.Contains(r.stderr, " Container e2eside-side-1 Recreated") {
		t.Errorf("up with web changed: side stopped first and made again:\n%s", r.stderr)
	}
	ask("web 2\n", "web made again")
	if after := p.ids(); after["e2eside-side-1"] == before["e2eside-side-1"] {
		t.Error("side was not made again with web")
	}

	r = p.ok("restart", "web")
	if w, sd := strings.Index(r.stderr, "e2eside-web-1 Started"), strings.Index(r.stderr, "e2eside-side-1 Started"); w < 0 || sd < w {
		t.Errorf("restart web: web, then side:\n%s", r.stderr)
	}
	ask("web 2\n", "restart web")
	r = p.ok("stop", "web")
	if sd, w := strings.Index(r.stderr, "e2eside-side-1 Stopped"), strings.Index(r.stderr, "e2eside-web-1 Stopping"); sd < 0 || w < sd {
		t.Errorf("stop web: side, then web:\n%s", r.stderr)
	}
	p.ok("start", "web")
	ask("web 2\n", "stop and start web")
	if got := p.ok("run", "--rm", "-T", "side", "sh", "-c", askLocalhost).stdout; got != "web 2\n" {
		t.Errorf("run side: %q", got)
	}

	p.ok("down", "-t", "1")
	if r := p.run("up", "-d", "--no-deps", "side"); r.code == 0 || !strings.Contains(r.stderr, "cannot share network namespace with service web: container missing") {
		t.Errorf("up side without web: %+v", r)
	}
	p.run("down", "-t", "0")

	// network_mode container:NAME, of a container not the project's.
	s.ok(append([]string{"run", "-d", "--name", "e2eside-ext", image}, served("ext")...)...)
	q := newComposeProject(t, s, map[string]string{"compose.yaml": `name: e2eext
services:
  side:
    image: ` + image + `
    init: true
    command: ["sleep", "1000"]
    network_mode: container:e2eside-ext
`})
	q.ok("up", "-d")
	var got string
	eventually(20*time.Second, func() bool {
		got = q.run("exec", "-T", "side", "sh", "-c", askLocalhost).stdout
		return got == "ext\n"
	})
	if got != "ext\n" {
		t.Errorf("side in e2eside-ext's network: %q", got)
	}
	q.ok("down", "-t", "1")
}
