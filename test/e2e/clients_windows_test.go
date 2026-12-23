//go:build windows

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
)

// Docker's own tools against runwhp's Engine API, each where it is
// installed: RUNWHP_E2E_CLIENTS=1 runs Docker's Go SDK and
// testcontainers-go from test/clients/go; RUNWHP_E2E_PYTHON names a python
// with test/clients/python's requirements; RUNWHP_E2E_COMPOSE_PLUGIN names
// Docker Compose's docker-compose.exe; RUNWHP_E2E_DEVCONTAINER names the
// Dev Containers CLI's devcontainer.js. Each needs RUNWHP_E2E_DOCKER too.

// The k3s server Testcontainers' k3s module runs, and the pause image its
// pods start with, which the Go client's test loads into it. The clients
// run their k3s tests, with RUNWHP_E2E_K3S=1, on runwhp's own kernel only:
// WSL's has the netfilter pieces k3s uses as modules, which that
// configuration does not load.
const (
	k3sImage = "rancher/k3s:v1.37.4-k3s1"
	k3sPause = "rancher/mirrored-pause:3.10.2"
)

// clientsAPI is a test's API with the images the clients' tests use.
func clientsAPI(t *testing.T, images ...string) *dockerAPI {
	d := newDockerAPI(t)
	for _, ref := range append([]string{alpine}, images...) {
		d.image(ref)
	}
	return d
}

// run runs a client with the API's environment, and more, in dir.
func (d *dockerAPI) run(dir string, extraEnv []string, name string, args ...string) result {
	d.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(d.env(), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// TestGoClients runs testcontainers-go, its k3s module on runwhp's own
// kernel, and Docker's Go SDK, with Ryuk on:
// it reaches the API through Docker's socket in its container, bound to
// the API's pipe, as testcontainers-go binds the pipe DOCKER_HOST names.
func TestGoClients(t *testing.T) {
	parallel(t)
	if os.Getenv("RUNWHP_E2E_CLIENTS") != "1" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_CLIENTS=1 to run Docker's Go clients")
	}
	images := []string{"nginx:alpine", "redis:7-alpine", "testcontainers/ryuk:0.14.0"}
	env := []string{"RUNWHP_E2E_CLIENTS=1", "TESTCONTAINERS_RYUK_DISABLED=false", "GOFLAGS=-mod=mod"}
	if !otherKernel() {
		bigMemory(t, 2)
		images, env = append(images, k3sImage, k3sPause), append(env, "RUNWHP_E2E_K3S=1")
	}
	d := clientsAPI(t, images...)
	goExe := filepath.Join(runtime.GOROOT(), "bin", "go.exe")
	dir, _ := filepath.Abs(filepath.Join("..", "clients", "go"))
	r := d.run(dir, env, goExe, "test", "-count=1", "-v", "-timeout", "15m", "./...")
	if r.code != 0 {
		t.Errorf("go test in test/clients/go: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	} else {
		t.Logf("%s", lastLines(r.stdout, 12))
	}
	d.noAnonymousVolumes()
}

// noAnonymousVolumes checks that what ran left no anonymous volume behind.
func (d *dockerAPI) noAnonymousVolumes() {
	d.t.Helper()
	if vs := d.dok("volume", "ls", "-q", "--filter", "label=com.docker.volume.anonymous"); vs != "" {
		d.t.Errorf("anonymous volumes left:\n%s", vs)
	}
}

// TestDockerPy runs docker-py, found through DOCKER_HOST, then through
// the docker CLI's current context alone.
func TestDockerPy(t *testing.T) {
	parallel(t)
	python := os.Getenv("RUNWHP_E2E_PYTHON")
	if python == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_PYTHON to a python with test/clients/python's requirements")
	}
	d := clientsAPI(t, "docker:cli")
	script, _ := filepath.Abs(filepath.Join("..", "clients", "python", "test_dockerpy.py"))
	if r := d.run(t.TempDir(), nil, python, "-I", script); r.code != 0 {
		t.Errorf("docker-py through DOCKER_HOST: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}

	// With a context of its own as the current one, and no DOCKER_HOST.
	config := t.TempDir()
	sum := sha256.Sum256([]byte("e2e"))
	meta := filepath.Join(config, "contexts", "meta", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	ctxJSON := fmt.Sprintf(`{"Name":"e2e","Metadata":{},"Endpoints":{"docker":{"Host":%q,"SkipTLSVerify":false}}}`, d.host())
	os.WriteFile(filepath.Join(meta, "meta.json"), []byte(ctxJSON), 0o644)
	os.WriteFile(filepath.Join(config, "config.json"), []byte(`{"currentContext":"e2e"}`), 0o644)
	cmd := exec.Command(python, "-I", script, "context")
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !strings.EqualFold(k, "DOCKER_HOST") && !strings.EqualFold(k, "DOCKER_CONFIG") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "DOCKER_CONFIG="+config)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("docker-py through the current context: %v\n%s", err, out)
	}
}

// TestDockerCompose runs a project with Docker Compose through the API: a
// service built with the classic builder, which Compose falls back to
// without buildx, one waiting for another's health, random and fixed host
// ports, a named volume and two networks; then exec, top, logs, stop and
// start, run, and down with its volumes and images; and an attached up.
func TestDockerCompose(t *testing.T) {
	parallel(t)
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	fixed := freePort(t)
	dir := buildDir(t, map[string]string{
		"compose.yaml": `services:
  db:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "echo db up; touch /data/ready; exec sleep 1000"]
    volumes: [dbdata:/data]
    networks: [back]
    healthcheck: {test: ["CMD", "test", "-f", "/data/ready"], interval: 1s, retries: 30}
  app:
    build: ./app
    depends_on: {db: {condition: service_healthy}}
    networks: [back, front]
    ports: ["80"]
  web:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "echo fixed > /i && exec nc -lk -p 80 -e cat /i"]
    ports: ["127.0.0.1:` + fixed + `:80"]
    networks: [front]
  backup:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "while [ ! -e /data/ready ]; do sleep 0.2; done; echo saw ready; exec sleep 1000"]
    volumes: [dbdata:/data:ro]
    deploy: {replicas: 2}
volumes:
  dbdata: {}
networks:
  back:
    internal: true
    ipam: {config: [{subnet: 10.147.0.0/24, gateway: 10.147.0.254, aux_addresses: {r: 10.147.0.2}}]}
    driver_opts: {com.docker.network.driver.mtu: "1400"}
  front: {}
`,
		"app/Dockerfile": "FROM alpine:3.20\nRUN echo built > /index.html\nCMD [\"nc\", \"-lk\", \"-p\", \"80\", \"-e\", \"cat\", \"/index.html\"]\n",
	})
	compose := func(args ...string) result {
		t.Helper()
		return d.run(dir, nil, d.docker, append([]string{"compose", "-p", "rwc"}, args...)...)
	}
	ok := func(args ...string) string {
		t.Helper()
		r := compose(args...)
		if r.code != 0 {
			t.Fatalf("docker compose %s: exit %d\n%s\n%s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
		}
		return r.stdout + r.stderr
	}
	t.Cleanup(func() { compose("down", "-v", "--rmi", "local", "-t", "0") })

	if out := ok("up", "-d", "--wait"); !strings.Contains(out, "classic builder") {
		t.Errorf("up gave no word of the classic builder:\n%s", out)
	}
	addr := firstAddr(ok("port", "app", "80"))
	if !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
		t.Fatalf("port app 80: %q", addr)
	}
	if got := tcpBody(t, addr); got != "built\n" {
		t.Errorf("the built app at %s: %q", addr, got)
	}
	if got := tcpBody(t, "127.0.0.1:"+fixed); got != "fixed\n" {
		t.Errorf("web at %s: %q", fixed, got)
	}
	// back is internal, on the subnet asked, its auxiliary address kept.
	if out := d.dok("network", "inspect", "-f", `{{.Internal}} {{range .IPAM.Config}}{{.Subnet}} {{.Gateway}} {{.AuxAddress}}{{end}} {{index .Options "com.docker.network.driver.mtu"}}`, "rwc_back"); out != "true 10.147.0.0/24 10.147.0.254 map[r:10.147.0.2] 1400\n" {
		t.Errorf("network inspect rwc_back: %q", out)
	}
	if out := ok("exec", "-T", "db", "sh", "-c", "cat /sys/class/net/eth0/mtu; ip -4 -o addr show eth0 | grep -o 'inet [0-9.]*'; ip route | grep -q default || echo no route"); !regexp.MustCompile(`^1400\ninet 10\.147\.0\.([13-9]|\d\d|1\d\d|2[0-4]\d|25[0-3])\nno route\n$`).MatchString(out) {
		t.Errorf("db on back: %q", out)
	}
	ps := ok("ps")
	for _, want := range []string{"rwc-app-1", "rwc-db-1", "rwc-web-1", "rwc-backup-1", "rwc-backup-2", "(healthy)", addr + "->80/tcp"} {
		if !strings.Contains(ps, want) {
			t.Errorf("ps lacks %q:\n%s", want, ps)
		}
	}
	// db and backup's replicas share dbdata: Compose made each container
	// before starting any, and the volume became shared as it did.
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if out := ok("logs", "backup"); strings.Count(out, "saw ready") == 2 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("backup's replicas never saw db's file on the volume they share:\n%s", out)
		}
	}
	if out := ok("exec", "-T", "app", "nc", "web", "80"); out != "fixed\n" {
		t.Errorf("exec app nc web 80: %q", out)
	}
	if out := ok("top", "app"); !strings.Contains(out, "nc -lk") {
		t.Errorf("top:\n%s", out)
	}
	if out := ok("logs", "db"); !strings.Contains(out, "db up") {
		t.Errorf("logs db: %q", out)
	}
	if r := d.cli("", "compose", "-p", "rwc", "ps", "--services"); r.code != 0 || strings.Fields(r.stdout) == nil ||
		!strings.Contains(r.stdout, "app") || !strings.Contains(r.stdout, "db") || !strings.Contains(r.stdout, "web") {
		t.Errorf("runwhp compose ps of Docker Compose's project: %+v", r)
	}
	ok("stop", "web")
	if out := ok("ps", "-a", "web"); !strings.Contains(out, "Exited") {
		t.Errorf("after stop:\n%s", out)
	}
	ok("start", "web")
	if got := tcpBody(t, "127.0.0.1:"+fixed); got != "fixed\n" {
		t.Errorf("web after start: %q", got)
	}
	if out := ok("run", "--rm", "--no-deps", "web", "echo", "once"); !strings.Contains(out, "once") {
		t.Errorf("run --rm: %q", out)
	}

	// The rest of Compose's commands, through the API.
	if out := ok("stats", "--no-stream"); !strings.Contains(out, "rwc-db-1") || !strings.Contains(out, "rwc-backup-2") {
		t.Errorf("stats --no-stream:\n%s", out)
	}
	if out := ok("volumes", "-q"); out != "rwc_dbdata\n" {
		t.Errorf("volumes -q: %q", out)
	}
	os.WriteFile(filepath.Join(dir, "in.txt"), []byte("copied\n"), 0o644)
	ok("cp", "in.txt", "web:/in.txt")
	ok("cp", "web:/in.txt", "back.txt")
	if b, _ := os.ReadFile(filepath.Join(dir, "back.txt")); string(b) != "copied\n" {
		t.Errorf("cp in and out of web: %q", b)
	}
	ok("export", "-o", "web.tar", "web")
	if fi, err := os.Stat(filepath.Join(dir, "web.tar")); err != nil || fi.Size() < 1<<20 {
		t.Errorf("export -o web.tar: %v", err)
	}
	ok("commit", "web", "rwc-commit:1")
	t.Cleanup(func() { d.docker1("rmi", "rwc-commit:1") })
	if out := d.dok("run", "--rm", "rwc-commit:1", "cat", "/in.txt"); out != "copied\n" {
		t.Errorf("the committed image: %q", out)
	}
	if out := ok("scale", "backup=1"); !strings.Contains(out, "rwc-backup-2 Removed") {
		t.Errorf("scale backup=1:\n%s", out)
	}
	ok("pause", "web")
	ok("unpause", "web")
	if out := ok("events", "--since", "1m", "--until", strconv.FormatInt(time.Now().Add(time.Second).Unix(), 10), "web"); !strings.Contains(out, " container pause ") ||
		!strings.Contains(out, " container unpause ") || strings.Contains(out, "rwc-db-1") {
		t.Errorf("events --since --until web:\n%s", out)
	}
	ok("down", "-v", "--rmi", "local", "-t", "0")
	if out := d.dok("ps", "-aq", "--filter", "label=com.docker.compose.project=rwc"); out != "" {
		t.Errorf("containers left after down: %q", out)
	}
	if out := d.dok("volume", "ls", "-q"); strings.Contains(out, "rwc_dbdata") {
		t.Errorf("volume left after down -v: %q", out)
	}

	// Attached, ended by a container's exit, whose code up gives.
	one := buildDir(t, map[string]string{"compose.yaml": `services:
  one:
    image: alpine:3.20
    command: ["sh", "-c", "echo attached; sleep 1; exit 3"]
  two:
    image: alpine:3.20
    init: true
    command: ["sleep", "1000"]
`})
	r := d.run(one, nil, d.docker, "compose", "-p", "rwc2", "up", "--abort-on-container-exit", "--exit-code-from", "one")
	if r.code != 3 || !strings.Contains(r.stdout, "attached") {
		t.Errorf("attached up: %+v", r)
	}
	d.run(one, nil, d.docker, "compose", "-p", "rwc2", "up", "-d")
	if r := d.run(one, nil, d.docker, "compose", "-p", "rwc2", "wait", "--down-project", "one"); r.code != 3 || !strings.Contains(r.stdout, "exited with status code 3") {
		t.Errorf("wait --down-project one: %+v", r)
	}
	if out := d.dok("ps", "-aq", "--filter", "label=com.docker.compose.project=rwc2"); out != "" {
		t.Errorf("containers left after wait --down-project: %q", out)
	}
}

// TestDockerComposePublish publishes a project with Docker Compose and with
// runwhp's compose, each reading what the other pushed with -f oci://.
func TestDockerComposePublish(t *testing.T) {
	parallel(t)
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	dir := buildDir(t, map[string]string{
		// Docker Compose rewrites an env_file to the end of its line, so
		// a flow sequence would break: a block one.
		"compose.yaml": "services:\n  web:\n    image: alpine:3.20\n    env_file:\n      - web.env\n    extends:\n      file: base.yaml\n      service: base\n",
		"base.yaml":    "services:\n  base:\n    command: [sh, -c, \"echo $$FROM_ENV\"]\n",
		"web.env":      "FROM_ENV=from-env-file\n",
	})
	other := t.TempDir()
	plugin1 := func(cwd string, args ...string) result {
		t.Helper()
		return d.run(cwd, nil, d.docker, append([]string{"compose", "--insecure-registry", host}, args...)...)
	}
	runwhp1 := func(cwd string, args ...string) result {
		t.Helper()
		cmd := command(t, append([]string{"compose"}, args...)...)
		cmd.Dir, cmd.Env = cwd, append(cmd.Env, "RUNWHP_ROOT="+d.root)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return result{stdout.String(), stderr.String(), exitCode(err)}
	}
	for _, tc := range []struct {
		by, ref string
		publish func(cwd string, args ...string) result
		read    func(cwd string, args ...string) result
	}{
		{"Docker Compose", host + "/e2e/by-plugin:1", plugin1, runwhp1},
		{"runwhp", host + "/e2e/by-runwhp:1", runwhp1, plugin1},
	} {
		if r := tc.publish(dir, "-p", "rwp", "publish", "--insecure-registry", "-y", "--with-env", tc.ref); r.code != 0 {
			t.Errorf("publish by %s: %+v", tc.by, r)
			continue
		}
		if r := tc.read(other, "-f", "oci://"+tc.ref, "config"); r.code != 0 || !strings.Contains(r.stdout, "FROM_ENV: from-env-file") ||
			!strings.Contains(r.stdout, "echo $") {
			t.Errorf("what %s published, read by the other: %+v", tc.by, r)
		}
	}
}

// TestDockerComposeRecreate changes services and brings them up again with
// Docker Compose, which makes each new container while the old one runs,
// and so holds a fixed port, a named volume's disk, or both.
func TestDockerComposeRecreate(t *testing.T) {
	parallel(t)
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	port, both := freePort(t), freePort(t)
	file := func(v string) string {
		return `services:
  port:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "echo port $$V > /i && exec nc -lk -p 80 -e cat /i"]
    environment: {V: "` + v + `"}
    ports: ["127.0.0.1:` + port + `:80"]
  vol:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "echo vol $$V >> /data/log; cat /data/log; exec sleep 1000"]
    environment: {V: "` + v + `"}
    volumes: [voldata:/data]
  both:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "echo both $$V >> /data/log; exec nc -lk -p 80 -e cat /data/log"]
    environment: {V: "` + v + `"}
    ports: ["127.0.0.1:` + both + `:80"]
    volumes: [bothdata:/data]
  anon:
    build: .
    init: true
    command: ["sh", "-c", "echo image $$V >> /img/log; echo file $$V >> /file/log; cat /img/log /file/log; exec sleep 1000"]
    environment: {V: "` + v + `"}
    volumes: [/file]
volumes:
  voldata: {}
  bothdata: {}
`
	}
	dir := buildDir(t, map[string]string{"compose.yaml": file("1"), "Dockerfile": "FROM alpine:3.20\nVOLUME /img\n"})
	compose := func(args ...string) result {
		t.Helper()
		return d.run(dir, nil, d.docker, append([]string{"compose", "-p", "rwr"}, args...)...)
	}
	up := func() {
		t.Helper()
		if r := compose("up", "-d", "-t", "1"); r.code != 0 {
			t.Fatalf("docker compose up: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
		}
	}
	t.Cleanup(func() { compose("down", "-v", "-t", "0") })
	up()
	if got := tcpBody(t, "127.0.0.1:"+both); got != "both 1\n" {
		t.Errorf("both, at first: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(file("2")), 0o644); err != nil {
		t.Fatal(err)
	}
	up()
	if got := tcpBody(t, "127.0.0.1:"+port); got != "port 2\n" {
		t.Errorf("port, recreated: %q", got)
	}
	if got := tcpBody(t, "127.0.0.1:"+both); got != "both 1\nboth 2\n" {
		t.Errorf("both, recreated: %q", got)
	}
	if r := compose("logs", "--no-log-prefix", "vol"); r.stdout != "vol 1\nvol 2\n" {
		t.Errorf("vol, recreated: %+v", r)
	}
	if r := compose("logs", "--no-log-prefix", "anon"); r.stdout != "image 1\nimage 2\nfile 1\nfile 2\n" {
		t.Errorf("anonymous volumes, recreated: %+v", r)
	}
	if vs := strings.Fields(d.dok("volume", "ls", "-q")); len(vs) != 4 {
		t.Errorf("volumes %q", vs)
	}
	// No volume became shared for it, and slower.
	for _, v := range []string{"rwr_voldata", "rwr_bothdata"} {
		if r := d.cli("", "volume", "inspect", v); r.code != 0 || strings.Contains(r.stdout, `"Shared": true`) {
			t.Errorf("volume inspect %s: %+v", v, r)
		}
	}
}

// installComposePlugin puts docker-compose.exe where the test's docker CLI
// finds its plugins.
func installComposePlugin(t *testing.T, d *dockerAPI, plugin string) {
	t.Helper()
	dir := filepath.Join(d.config, "cli-plugins")
	os.MkdirAll(dir, 0o755)
	data, err := os.ReadFile(plugin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.exe"), data, 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestDevcontainerCLI brings dev containers up with the Dev Containers
// CLI, the code VS Code's extension runs: from an image, from a Dockerfile
// with a feature, which it builds with the classic builder, and, with
// Docker Compose there, from a compose file; each takes a command, and
// writes into the workspace the host sees.
func TestDevcontainerCLI(t *testing.T) {
	parallel(t)
	js := os.Getenv("RUNWHP_E2E_DEVCONTAINER")
	if js == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_DEVCONTAINER to the Dev Containers CLI's devcontainer.js")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	d := clientsAPI(t)
	cases := map[string]map[string]string{
		"image":   {".devcontainer/devcontainer.json": `{"image": "alpine:3.20"}`},
		"feature": devcontainerFeature,
	}
	if plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN"); plugin != "" {
		installComposePlugin(t, d, plugin)
		cases["compose"] = map[string]string{
			".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yaml", "service": "dev", "workspaceFolder": "/workspace", "remoteUser": "guest"}`,
			".devcontainer/compose.yaml": `services:
  dev:
    image: alpine:3.20
    init: true
    command: ["sleep", "infinity"]
    volumes: ["..:/workspace"]
`,
		}
		// VS Code's templates with a database put the dev container in the
		// database's network, so that it reaches it on localhost.
		cases["compose-sidecar"] = map[string]string{
			".devcontainer/devcontainer.json": `{"dockerComposeFile": "compose.yaml", "service": "dev", "workspaceFolder": "/workspace"}`,
			// A name of its own, as the compose case's project is the
			// workspace folder's, which every case's is named alike.
			".devcontainer/compose.yaml": `name: e2esidecar
services:
  dev:
    image: alpine:3.20
    init: true
    command: ["sleep", "infinity"]
    volumes: ["..:/workspace"]
    network_mode: service:db
  db:
    image: alpine:3.20
    init: true
    command: ["sh", "-c", "echo db-here > /s; exec nc -lk -p 5432 -e cat /s"]
`,
		}
	}
	// docker-outside-of-docker binds Docker's socket into the container,
	// which reaches the API: the dev container's docker, as its own user
	// through the feature's proxy, lists it and runs another. Its image
	// comes from the e2e mirror, rather than from MCR into each store.
	cases["docker-outside-of-docker"] = map[string]string{
		".devcontainer/devcontainer.json": `{"image": "` + mirrored(t, "mcr.microsoft.com/devcontainers/base:bookworm") + `",
  "features": {"ghcr.io/devcontainers/features/docker-outside-of-docker:1": {}}}`,
	}
	// The cases share the API, each with a workspace of its own, as dev
	// containers of several folders do, but for docker-outside-of-docker:
	// the CLI builds every container's features into one fixed tag,
	// dev_container_feature_content_temp, which two cases with features
	// building at once on one daemon take from each other.
	var subtests []subtest
	for name, files := range cases {
		subtests = append(subtests, subtest{name, func(t *testing.T) {
			api := d
			if name == "docker-outside-of-docker" {
				api = clientsAPI(t)
			}
			devcontainerCase(t, api, node, js, name, files)
		}})
	}
	concurrently(t, subtests...)
}

// devcontainerFeature is a dev container from a Dockerfile with features,
// which Dev Containers builds on the Dockerfile's image: one of its own, and
// one that asks for a capability, as those for Go and Rust do.
var devcontainerFeature = map[string]string{
	".devcontainer/ptrace/devcontainer-feature.json": `{"id": "ptrace", "version": "1.0.0", "name": "ptrace", "capAdd": ["SYS_PTRACE"], "securityOpt": ["seccomp=unconfined"]}`,
	".devcontainer/ptrace/install.sh":                "#!/bin/sh\ntrue\n",
	".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile"},
  "features": {"./ptrace": {}, "ghcr.io/devcontainers/features/common-utils:2": {"installZsh": false, "installOhMyZsh": false, "upgradePackages": false, "username": "none"}}}`,
	".devcontainer/Dockerfile": "FROM alpine:3.20\nRUN echo from-dockerfile > /etc/marker\n",
}

// TestDevcontainerBuildx brings a dev container up from a Dockerfile with
// a feature with buildx installed, as Docker Desktop installs it: the Dev
// Containers CLI then builds through BuildKit, the feature's stage FROM
// the image it built first, which only runwhp's store has.
func TestDevcontainerBuildx(t *testing.T) {
	parallel(t)
	js := os.Getenv("RUNWHP_E2E_DEVCONTAINER")
	if js == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_DEVCONTAINER to the Dev Containers CLI's devcontainer.js")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	d := buildxAPI(t)
	devcontainerCase(t, d, node, js, "feature", devcontainerFeature)
}

// devcontainerCase brings a dev container up from files, execs in it, and
// checks what it sees.
func devcontainerCase(t *testing.T, d *dockerAPI, node, js, name string, files map[string]string) {
	t.Helper()
	ws := buildDir(t, files)
	t.Cleanup(func() {
		for _, id := range strings.Fields(d.docker1("ps", "-aq", "--filter", "label=devcontainer.local_folder="+ws).stdout) {
			d.docker1("rm", "-f", id)
		}
		// The project is named for the workspace's folder, 001 as every
		// case's is, so only the compose case brings it down, while the
		// others may still run.
		if name == "compose" {
			d.run(ws, nil, d.docker, "compose", "-p", strings.ToLower(filepath.Base(ws))+"_devcontainer", "down", "-t", "0")
		}
		if name == "compose-sidecar" {
			d.run(ws, nil, d.docker, "compose", "-p", "e2esidecar", "down", "-t", "0")
		}
	})
	// The CLI renames a file of one fixed name in the temp directory, which
	// another running at once may have open.
	tmp := t.TempDir()
	temp := []string{"TMP=" + tmp, "TEMP=" + tmp}
	// With buildx, the CLI heads the Dockerfile it builds with `# syntax=
	// docker/dockerfile:1.4`, which BuildKit, in the builder's guest, then
	// fetches from Docker Hub, the one part of a build the e2e mirror does
	// not serve: a token that took 60 s to come failed the build once. Left
	// out, BuildKit's own frontend, which takes the named contexts too,
	// builds it.
	bringUp := func() result {
		return d.run(ws, temp, node, js, "up", "--workspace-folder", ws, "--docker-path", d.docker, "--log-format", "json", "--omit-syntax-directive")
	}
	up := bringUp()
	// The Common Utilities feature installs 149 packages from Alpine's CDN,
	// which now and then resets a connection halfway, the host's own curl's
	// too: apk then says "vim-9.1.0707-r0: IO ERROR". A fault of the guest's
	// disk would come again.
	if up.code != 0 && regexp.MustCompile(`ERROR: [a-z0-9][^ ]*: IO ERROR`).MatchString(up.stdout+up.stderr) {
		t.Log("apk could not download a package; trying once more")
		up = bringUp()
	}
	outcome := lastJSONLine(up.stdout)
	if up.code != 0 || outcome["outcome"] != "success" {
		t.Fatalf("devcontainer up: exit %d, %v\n%s\n%s", up.code, outcome, lastLines(up.stdout, 30), up.stderr)
	}
	folder, _ := outcome["remoteWorkspaceFolder"].(string)
	// The remoteUser, root or not, owns the workspace: it may write there
	// and change a host file's mode.
	ex := d.run(ws, temp, node, js, "exec", "--workspace-folder", ws, "--docker-path", d.docker,
		"sh", "-ec", "uname -s; if [ -e /etc/marker ]; then cat /etc/marker; fi; id -un; cd "+folder+
			"; echo from-the-container > written; chmod 700 .devcontainer/devcontainer.json")
	if user, ok := outcome["remoteUser"].(string); ex.code != 0 || !ok || !strings.Contains(ex.stdout, "Linux") || !strings.Contains(ex.stdout, user+"\n") {
		t.Errorf("devcontainer exec: %+v", ex)
	}
	if name == "compose-sidecar" {
		// The dev container reaches the database on localhost.
		ex := d.run(ws, temp, node, js, "exec", "--workspace-folder", ws, "--docker-path", d.docker,
			"sh", "-c", "for i in $(seq 50); do nc localhost 5432 </dev/null && break; sleep 0.2; done")
		if ex.code != 0 || !strings.Contains(ex.stdout, "db-here\n") {
			t.Errorf("the database on localhost: %+v", ex)
		}
	}
	if name == "feature" && !strings.Contains(ex.stdout, "from-dockerfile") {
		t.Errorf("the Dockerfile's image was not used: %q", ex.stdout)
	}
	if name == "feature" {
		if got := d.dok("inspect", "-f", "{{.HostConfig.CapAdd}}", outcome["containerId"].(string)); strings.TrimSpace(got) != "[CAP_SYS_PTRACE]" {
			t.Errorf("the feature's capability: %q", got)
		}
	}
	if b, err := os.ReadFile(filepath.Join(ws, "written")); err != nil || string(b) != "from-the-container\n" {
		t.Errorf("the workspace as the host sees it: %q, %v", b, err)
	}
	if name == "docker-outside-of-docker" {
		// The feature relays Docker's socket to its user through socat,
		// which closes a connection 0.5 s after one side shuts its writes,
		// as the docker CLI's attach does at once: an attached run whose
		// output comes later prints nothing, with Docker 29 as with runwhp,
		// so the nested container's output is read from its logs.
		ex := d.run(ws, temp, node, js, "exec", "--workspace-folder", ws, "--docker-path", d.docker,
			"sh", "-c", "id -un; docker ps --format '{{.Label \"devcontainer.local_folder\"}}'; "+
				"id=$(docker run -d "+alpine+" echo nested) && docker wait $id >/dev/null && docker logs $id && docker rm $id >/dev/null")
		// The label has the folder as Dev Containers spells it, its
		// drive letter in lower case.
		if ex.code != 0 || !strings.Contains(ex.stdout, "vscode\n") || !strings.Contains(strings.ToLower(ex.stdout), strings.ToLower(ws)) ||
			!strings.Contains(ex.stdout, "nested\n") {
			t.Errorf("docker in the dev container: %+v", ex)
		}
		// Its image, run by hand, is no dev container.
		image := strings.TrimSpace(d.docker1("inspect", "-f", "{{.Config.Image}}", outcome["containerId"].(string)).stdout)
		r := d.docker1("run", "--rm", "-v", ws+":/w", "--entrypoint", "stat", image, "-c", "%U", "/w/.devcontainer")
		if r.code != 0 || r.stdout != "root\n" {
			t.Errorf("the dev container's image %s run by hand: %+v", image, r)
		}
	}
}

func lastJSONLine(s string) map[string]any {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var m map[string]any
		if json.Unmarshal([]byte(lines[i]), &m) == nil && m["outcome"] != nil {
			return m
		}
	}
	return nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// tcpBody reads what a server at addr sends, trying for 20 s while
// nothing answers.
func tcpBody(t *testing.T, addr string) string {
	t.Helper()
	var last error
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			last = err
			continue
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		b, _ := io.ReadAll(c)
		c.Close()
		if len(b) > 0 {
			return string(b)
		}
	}
	t.Errorf("nothing served at %s: %v", addr, last)
	return ""
}
