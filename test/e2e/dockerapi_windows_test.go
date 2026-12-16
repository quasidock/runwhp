//go:build windows

package e2e

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/google/go-containerregistry/pkg/registry"
)

// The docker CLI's tests need Docker's static Windows CLI, docker.exe,
// named by RUNWHP_E2E_DOCKER; they are skipped without it.

// dockerAPI is runwhp's Engine API serving a store of the test's own, and
// the docker CLI pointed at it.
type dockerAPI struct {
	*ownStore
	t      *testing.T
	docker string
	pipe   string
	config string // DOCKER_CONFIG, of the test's own
}

var pipeSeq atomic.Int32

// newDockerAPI starts an API for the test, with docker-api start's flags
// beyond its pipe.
func newDockerAPI(t *testing.T, flags ...string) *dockerAPI {
	t.Helper()
	docker := os.Getenv("RUNWHP_E2E_DOCKER")
	if docker == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_DOCKER to docker.exe to run the docker CLI's tests")
	}
	s := newOwnStore(t)
	d := &dockerAPI{ownStore: s, t: t, docker: docker, config: t.TempDir(),
		pipe: fmt.Sprintf(`\\.\pipe\runwhp_engine-e2e-%d-%d`, os.Getpid(), pipeSeq.Add(1))}
	r := s.ok(append([]string{"docker-api", "start", "--pipe", d.pipe}, flags...)...)
	if !strings.Contains(r.stdout, d.pipe) {
		t.Fatalf("docker-api start:\n%s", r.stdout)
	}
	t.Cleanup(func() {
		if t.Failed() {
			d.logFailure()
		}
		// Containers first: their runwhps hold the store's files.
		for _, id := range strings.Fields(d.docker1("ps", "-aq").stdout) {
			d.docker1("rm", "-f", id)
		}
		s.cli("", "docker-api", "stop", "--pipe", d.pipe)
	})
	return d
}

// logFailure prints what a failed test's API saw last: its log, but for
// pings, and the builder's, if it made one.
func (d *dockerAPI) logFailure() {
	var keep []string
	for _, line := range lines(d.apiLog()) {
		if !strings.Contains(line, "/_ping") {
			keep = append(keep, line)
		}
	}
	d.t.Logf("the API's log, last lines:\n%s", lastLines(strings.Join(keep, "\n"), 60))
	if r := d.cli("", "logs", "--tail", "60", "runwhp_buildkit"); r.code == 0 {
		d.t.Logf("the builder's log, last lines:\n%s%s", r.stdout, r.stderr)
	}
}

func (d *dockerAPI) cmd(stdin io.Reader, args ...string) *exec.Cmd {
	cmd := exec.Command(d.docker, args...)
	cmd.Env = d.env()
	cmd.Stdin = stdin
	return cmd
}

// env is the environment of a client of the test's API: DOCKER_HOST, a
// docker configuration of the test's own, and its store.
func (d *dockerAPI) env() []string {
	return append(os.Environ(), "DOCKER_HOST="+d.host(), "DOCKER_CONFIG="+d.config,
		"RUNWHP_ROOT="+d.root, "DOCKER_CLI_HINTS=false")
}

// host is DOCKER_HOST for the test's API.
func (d *dockerAPI) host() string { return "npipe://" + strings.ReplaceAll(d.pipe, `\`, "/") }

// docker1 runs the docker CLI with args, and gives what it printed.
func (d *dockerAPI) docker1(args ...string) result { return d.dockerIn(nil, args...) }

func (d *dockerAPI) dockerIn(stdin io.Reader, args ...string) result {
	d.t.Helper()
	cmd := d.cmd(stdin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// dok runs the docker CLI and fails the test unless it exits 0.
func (d *dockerAPI) dok(args ...string) string {
	d.t.Helper()
	r := d.docker1(args...)
	if r.code != 0 {
		d.t.Fatalf("docker %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r.stdout
}

// image pulls ref from the e2e mirror through the API, and names it ref
// too, so that tests use the names they know.
func (d *dockerAPI) image(ref string) string {
	d.t.Helper()
	there := mirrored(d.t, ref)
	d.dok("pull", there)
	d.dok("tag", there, ref)
	return ref
}

// get asks the API at path and decodes its JSON answer.
func (d *dockerAPI) get(path string, v any) {
	d.t.Helper()
	resp, err := d.client().Get("http://runwhp/v1.56" + path)
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		d.t.Fatalf("GET %s: %s\n%s", path, resp.Status, data)
	}
	if err := json.Unmarshal(data, v); err != nil {
		d.t.Fatalf("GET %s: %v\n%s", path, err, data)
	}
}

func (d *dockerAPI) client() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return winio.DialPipeContext(ctx, d.pipe)
	}}}
}

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

// TestDockerRun runs containers with the docker CLI as runwhp's run would.
func TestDockerRun(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	if v := d.dok("version", "--format", "{{.Server.APIVersion}} {{.Server.Os}}"); v != "1.56 linux\n" {
		t.Errorf("version: %q", v)
	}
	if info := d.dok("info", "--format", "{{.OSType}} {{.Driver}} {{.DefaultRuntime}}"); info != "linux runwhp runwhp\n" {
		t.Errorf("info: %q", info)
	}
	if out := d.dok("run", "--rm", img, "echo", "hello"); out != "hello\n" {
		t.Errorf("run: %q", out)
	}
	r := d.docker1("run", "--rm", img, "sh", "-c", "echo out; echo err >&2; exit 3")
	if r.stdout != "out\n" || r.stderr != "err\n" || r.code != 3 {
		t.Errorf("streams and exit code: %+v", r)
	}
	r = d.dockerIn(strings.NewReader("line one\nline two\n"), "run", "--rm", "-i", img, "sh", "-c", "wc -l")
	if strings.TrimSpace(r.stdout) != "2" || r.code != 0 {
		t.Errorf("run -i: %+v", r)
	}
	if out := d.dok("run", "--rm", "-t", img, "sh", "-c", "test -t 1 && echo tty"); strings.TrimSpace(out) != "tty" {
		t.Errorf("run -t: %q", out)
	}
	// A container writing as fast as it can, to a docker CLI reading
	// slowly: its output waits for the attach, which gets every byte.
	slow := &slowCounter{delay: 2 * time.Millisecond}
	cmd := d.cmd(nil, "run", "--rm", img, "head", "-c", "67108864", "/dev/zero")
	cmd.Stdout = slow
	if err := cmd.Run(); err != nil || slow.n != 64<<20 {
		t.Errorf("run of 64 MiB attached: %v, %d bytes", err, slow.n)
	}
	// One that reads for seconds after the container, or the command, ends.
	_, wait := slowStart(t, d.cmd(nil, "run", "--rm", img, "sh", "-c", "head -c 1048576 /dev/zero; exit 3"))
	if code := wait(); code != 3 {
		t.Errorf("run read slowly: exit %d", code)
	}
	d.dok("run", "-d", "--name", "slowexec", img, "sleep", "300")
	_, wait = slowStart(t, d.cmd(nil, "exec", "slowexec", "sh", "-c", "head -c 1048576 /dev/zero; exit 3"))
	if code := wait(); code != 3 {
		t.Errorf("exec read slowly: exit %d", code)
	}
	d.dok("rm", "-f", "slowexec")
	out := d.dok("run", "--rm", "-e", "A=1", "-w", "/tmp", "-u", "nobody", "--hostname", "box", img, "sh", "-c", "echo $A $(pwd) $(id -u) $(hostname)")
	if out != "1 /tmp 65534 box\n" {
		t.Errorf("env, workdir, user, hostname: %q", out)
	}
	// --dns and its kin, which inspect reports as Docker's does.
	d.dok("run", "--name", "dnsbox", "--dns", "192.0.2.53", "--dns-search", "corp.test", "--dns-option", "timeout:1", img, "true")
	if out := d.dok("inspect", "-f", "{{json .HostConfig.Dns}} {{json .HostConfig.DnsSearch}} {{json .HostConfig.DnsOptions}}", "dnsbox"); out != `["192.0.2.53"] ["corp.test"] ["timeout:1"]`+"\n" {
		t.Errorf("inspect's DNS: %q", out)
	}
	d.dok("rm", "dnsbox")
	if out := d.dok("run", "--rm", "--dns", "192.0.2.53", "--dns-search", "corp.test", "--dns-option", "timeout:1", img, "cat", "/etc/resolv.conf"); out != "nameserver 192.0.2.53\nsearch corp.test\noptions timeout:1\n" {
		t.Errorf("resolv.conf: %q", out)
	}

	before := d.dok("ps", "-aq")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--network", "host"}, "--network host"},
		{[]string{"--ip6", "fd5e::9"}, "user-specified IP address is supported on user-defined networks only"},
		{[]string{"-p", "132:132/sctp"}, "sctp ports cannot be published"},
		{[]string{"--cap-add", "SYS_BOOT"}, "--cap-add SYS_BOOT"},
		{[]string{"--mount", "type=npipe,source=C:\\x,target=/x"}, "not a named pipe"},
	} {
		r := d.docker1(append(append([]string{"run", "--rm"}, tc.args...), img, "true")...)
		if r.code == 0 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("run %v: exit %d, stderr %q; want a refusal naming %s", tc.args, r.code, r.stderr, tc.want)
		}
	}
	if after := d.dok("ps", "-aq"); after != before {
		t.Errorf("refusals left containers: %q", after)
	}
}

// TestDockerLifecycle stops, starts, pauses, renames, waits for and
// removes containers, and follows them in ps, logs, inspect and events.
func TestDockerLifecycle(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	since := time.Now().Add(-time.Second).Unix()
	d.dok("run", "-d", "--name", "ticker", "--label", "app=demo", "--health-cmd", "true", "--health-interval", "1s",
		img, "sh", "-c", "i=0; trap 'echo got TERM; exit 7' TERM; while true; do echo tick $i; i=$((i+1)); sleep 0.2; done")
	if out := d.dok("ps", "--filter", "label=app=demo", "--format", "{{.Names}}"); out != "ticker\n" {
		t.Errorf("ps --filter label: %q", out)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(d.dok("ps", "--format", "{{.Status}}"), "(healthy)") {
		if time.Now().After(deadline) {
			t.Fatalf("never healthy: %s", d.dok("ps"))
		}
		time.Sleep(200 * time.Millisecond)
	}
	if out := d.dok("logs", "--tail", "2", "ticker"); len(lines(out)) != 2 || !strings.HasPrefix(out, "tick ") {
		t.Errorf("logs --tail 2: %q", out)
	}
	if out := d.dok("logs", "-t", "--tail", "1", "ticker"); !strings.Contains(out, "Z tick ") {
		t.Errorf("logs -t: %q", out)
	}
	d.dok("pause", "ticker")
	if st := d.dok("inspect", "-f", "{{.State.Status}} {{.State.Paused}}", "ticker"); st != "paused true\n" {
		t.Errorf("paused: %q", st)
	}
	d.dok("unpause", "ticker")
	d.dok("rename", "ticker", "tocker")
	d.dok("stop", "-t", "5", "tocker")
	if out := d.dok("logs", "--tail", "1", "tocker"); out != "got TERM\n" {
		t.Errorf("stop sent no TERM: %q", out)
	}
	if code := d.dok("wait", "tocker"); code != "7\n" {
		t.Errorf("wait: %q", code)
	}
	if st := d.dok("inspect", "-f", "{{.State.Status}} {{.State.ExitCode}} {{.Name}} {{.Config.Labels.app}}", "tocker"); st != "exited 7 /tocker demo\n" {
		t.Errorf("inspect: %q", st)
	}
	d.dok("start", "tocker")
	d.dok("kill", "-s", "TERM", "tocker")
	if code := d.dok("wait", "tocker"); code != "7\n" {
		t.Errorf("kill -s TERM, wait: %q", code)
	}
	d.dok("restart", "-t", "1", "tocker")
	if st := d.dok("inspect", "-f", "{{.State.Running}}", "tocker"); st != "true\n" {
		t.Errorf("restart: %q", st)
	}
	if out := d.dok("update", "--restart", "on-failure:3", "tocker"); out != "tocker\n" {
		t.Errorf("update: %q", out)
	}
	if st := d.dok("inspect", "-f", "{{.HostConfig.RestartPolicy.Name}} {{.HostConfig.RestartPolicy.MaximumRetryCount}}", "tocker"); st != "on-failure 3\n" {
		t.Errorf("restart policy after update: %q", st)
	}
	// A guest that grows, as one on runwhp's kernel does, can have its
	// memory changed while it runs; any other cannot.
	if d.docker1("exec", "tocker", "sh", "-c", "ls /sys/bus/virtio/drivers/virtio_mem | grep -q virtio").code == 0 {
		if out := d.dok("update", "--memory", "1g", "tocker"); out != "tocker\n" {
			t.Errorf("update --memory of a running container: %q", out)
		}
		if out := d.dok("exec", "tocker", "cat", "/sys/fs/cgroup/memory.max"); out != "1073741824\n" {
			t.Errorf("memory.max after update --memory 1g: %q", out)
		}
		if out := d.dok("inspect", "-f", "{{.HostConfig.Memory}}", "tocker"); out != "1073741824\n" {
			t.Errorf("memory after update --memory 1g: %q", out)
		}
		if r := d.docker1("update", "--memory", "64m", "tocker"); r.code == 0 {
			t.Errorf("update --memory 64m: %+v", r)
		}
	} else if r := d.docker1("update", "--memory", "1g", "--restart", "always", "tocker"); r.code == 0 || !strings.Contains(r.stderr, "stop the container first") {
		t.Errorf("update --memory of a running container: %+v", r)
	}
	if out := d.dok("update", "--cpus", "0.5", "--pids-limit", "50", "tocker"); out != "tocker\n" {
		t.Errorf("update --cpus: %q", out)
	}
	if out := d.dok("inspect", "-f", "{{.HostConfig.NanoCpus}} {{.HostConfig.PidsLimit}} {{.HostConfig.RestartPolicy.Name}}", "tocker"); out != "500000000 50 on-failure\n" {
		t.Errorf("after update: %q", out)
	}
	if out := d.dok("exec", "tocker", "cat", "/sys/fs/cgroup/cpu.max", "/sys/fs/cgroup/pids.max"); out != "50000 100000\n50\n" {
		t.Errorf("limits after update: %q", out)
	}
	d.dok("rm", "-f", "tocker")

	d.dok("create", "--name", "later", img, "sh", "-c", "echo started; exit 2")
	r := d.docker1("start", "-a", "later")
	if r.stdout != "started\n" || r.code != 2 {
		t.Errorf("start -a: %+v", r)
	}
	r = d.docker1("rm", "later")
	if r.code != 0 {
		t.Errorf("rm: %+v", r)
	}
	r = d.docker1("rm", "nosuch")
	if r.code == 0 || !strings.Contains(r.stderr, "No such container: nosuch") {
		t.Errorf("rm nosuch: %+v", r)
	}

	evs := d.dok("events", "--since", fmt.Sprint(since), "--until", fmt.Sprint(time.Now().Unix()+1),
		"--filter", "container=later", "--format", "{{.Action}}")
	if got := strings.Join(lines(evs), ","); got != "create,attach,start,die,destroy" {
		t.Errorf("events: %s", got)
	}
	// A stop's and a restart's events, as Docker Compose watches for them:
	// a kill with the stop signal, the die and the stop; a restart's start
	// and restart.
	evs = d.dok("events", "--since", fmt.Sprint(since), "--until", fmt.Sprint(time.Now().Unix()+1),
		"--filter", "container=tocker", "--format", "{{.Action}} {{index .Actor.Attributes \"signal\"}}")
	got := strings.Join(lines(evs), ",")
	for _, want := range []string{"kill 15", "stop ", "restart ", "rename "} {
		if !strings.Contains(got, want) {
			t.Errorf("events of tocker lack %q: %s", want, got)
		}
	}

	// A container made without a name gets one, as Docker's do.
	id := strings.TrimSpace(d.dok("create", img, "true"))
	if name := d.dok("inspect", "-f", "{{.Name}}", id); !regexp.MustCompile(`^/[a-z]+_[a-z]+[0-9]?\n$`).MatchString(name) {
		t.Errorf("made-up name %q", name)
	}
	d.dok("rm", id)
}

// TestDockerExec runs commands in a running container.
func TestDockerExec(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	d.dok("run", "-d", "--name", "ex", img, "sleep", "600")
	r := d.docker1("exec", "ex", "sh", "-c", "echo in; exit 4")
	if r.stdout != "in\n" || r.code != 4 {
		t.Errorf("exec: %+v", r)
	}
	if out := d.dok("exec", "-e", "B=2", "-w", "/etc", "-u", "nobody", "ex", "sh", "-c", "echo $B $(pwd) $(id -u)"); out != "2 /etc 65534\n" {
		t.Errorf("exec -e -w -u: %q", out)
	}
	r = d.dockerIn(strings.NewReader("from stdin\n"), "exec", "-i", "ex", "cat")
	if r.stdout != "from stdin\n" || r.code != 0 {
		t.Errorf("exec -i: %+v", r)
	}
	d.dok("exec", "-d", "ex", "sh", "-c", "sleep 0.3; echo done > /tmp/d; exit 5")
	time.Sleep(time.Second)
	if out := d.dok("exec", "ex", "cat", "/tmp/d"); out != "done\n" {
		t.Errorf("exec -d: %q", out)
	}
	// The detached exec's inspect says how it ended.
	var execs struct{ ExecIDs []string }
	d.get("/containers/ex/json", &execs)
	ended := 0
	for _, id := range execs.ExecIDs {
		var ex struct {
			Running       bool
			ExitCode      *int
			ProcessConfig struct{ Arguments []string }
		}
		d.get("/exec/"+id+"/json", &ex)
		if len(ex.ProcessConfig.Arguments) == 2 && strings.HasSuffix(ex.ProcessConfig.Arguments[1], "exit 5") {
			if ex.Running || ex.ExitCode == nil || *ex.ExitCode != 5 {
				t.Errorf("exec -d's inspect: running %v, exit code %s", ex.Running, fmtIntPtr(ex.ExitCode))
			}
			ended++
		}
	}
	if ended != 1 {
		t.Errorf("found %d detached execs among %q", ended, execs.ExecIDs)
	}
	// docker top, as ps -ef and ps aux show the processes.
	if out := d.dok("top", "ex"); !strings.HasPrefix(out, "UID") || !strings.Contains(out, "sleep 600") {
		t.Errorf("top: %q", out)
	}
	if out := d.dok("top", "ex", "aux"); !strings.HasPrefix(out, "USER") || !strings.Contains(out, "sleep 600") {
		t.Errorf("top aux: %q", out)
	}
	if r := d.docker1("top", "ex", "-o", "pid"); r.code == 0 || !strings.Contains(r.stderr, "not supported") {
		t.Errorf("top -o pid: %+v", r)
	}
	// A second start of an exec, as Docker Compose's watch starts its rm:
	// attached, the stream, with why on stdout; detached, a conflict.
	post := func(path, body string) (int, []byte) {
		t.Helper()
		resp, err := d.client().Post("http://runwhp/v1.56"+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, data
	}
	code, data := post("/containers/ex/exec", `{"Cmd":["true"],"AttachStdout":true,"AttachStderr":true}`)
	var made struct{ Id string }
	if json.Unmarshal(data, &made); code != http.StatusCreated || made.Id == "" {
		t.Fatalf("exec create: %d %s", code, data)
	}
	if code, data := post("/exec/"+made.Id+"/start", `{}`); code != http.StatusOK || len(data) != 0 {
		t.Errorf("exec start: %d %q", code, data)
	}
	msg := "exec command " + made.Id + " has already run\r\n"
	want := append([]byte{1, 0, 0, 0, 0, 0, 0, byte(len(msg))}, msg...)
	if code, data := post("/exec/"+made.Id+"/start", `{}`); code != http.StatusOK || string(data) != string(want) {
		t.Errorf("exec started again: %d %q", code, data)
	}
	if code, data := post("/exec/"+made.Id+"/start", `{"Detach":true}`); code != http.StatusConflict ||
		!strings.Contains(string(data), `"message":"exec command `+made.Id+` has already run"`) {
		t.Errorf("exec started again, detached: %d %s", code, data)
	}
	d.dok("stop", "-t", "0", "ex")
	if r := d.docker1("exec", "ex", "true"); r.code == 0 || !strings.Contains(r.stderr, "not running") {
		t.Errorf("exec in a stopped container: %+v", r)
	}
	if r := d.docker1("top", "ex"); r.code == 0 || !strings.Contains(r.stderr, "is not running") {
		t.Errorf("top of a stopped container: %+v", r)
	}
}

// TestDockerFiles copies files in and out of running and stopped
// containers, and diffs, exports and commits them.
func TestDockerFiles(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in.txt"), []byte("copied in\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.dok("run", "-d", "--name", "fs", img, "sleep", "600")
	for _, state := range []string{"running", "stopped"} {
		d.dok("cp", filepath.Join(dir, "in.txt"), "fs:/root/"+state+".txt")
		out := filepath.Join(dir, state+"-out.txt")
		d.dok("cp", "fs:/root/"+state+".txt", out)
		if data, _ := os.ReadFile(out); string(data) != "copied in\n" {
			t.Errorf("%s: cp round trip gave %q", state, data)
		}
		if diff := d.dok("diff", "fs"); !strings.Contains(diff, "A /root/"+state+".txt") {
			t.Errorf("%s: diff:\n%s", state, diff)
		}
		if state == "running" {
			d.dok("stop", "-t", "0", "fs")
		}
	}
	if r := d.docker1("cp", "fs:/nosuch", dir); r.code == 0 || !strings.Contains(r.stderr, "Could not find the file /nosuch") {
		t.Errorf("cp of a missing file: %+v", r)
	}
	cmd := d.cmd(nil, "export", "fs")
	tarOut, err := cmd.Output()
	if err != nil || !bytes.Contains(tarOut, []byte("root/running.txt")) || !bytes.Contains(tarOut, []byte("etc/alpine-release")) {
		t.Errorf("export: %v, %d bytes", err, len(tarOut))
	}
	id := strings.TrimSpace(d.dok("commit", "-c", `CMD ["cat","/root/stopped.txt"]`, "fs", "committed:1"))
	if !strings.HasPrefix(id, "sha256:") {
		t.Errorf("commit: %q", id)
	}
	if out := d.dok("run", "--rm", "committed:1"); out != "copied in\n" {
		t.Errorf("run of the commit: %q", out)
	}
}

// basicAuthRegistry is a registry that wants user and password.
func basicAuthRegistry(t *testing.T, user, password string) string {
	t.Helper()
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="e2e"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.Replace(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1", "localhost", 1)
}

// TestDockerImages pulls, lists, tags, removes, saves, loads, imports,
// builds and pushes images, and logs in to a registry.
func TestDockerImages(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	there := mirrored(t, alpine)
	if out := d.dok("pull", there); !strings.Contains(out, "Pull complete") || !strings.Contains(out, "Status: Downloaded newer image") {
		t.Errorf("pull:\n%s", out)
	}
	if out := d.dok("pull", there); !strings.Contains(out, "Already exists") || !strings.Contains(out, "Image is up to date") {
		t.Errorf("pull again:\n%s", out)
	}
	img := d.image(alpine)
	id := d.imageID(img)
	if got := d.dok("image", "inspect", "-f", "{{.Id}} {{.Os}}/{{.Architecture}}", img); got != id+" linux/amd64\n" {
		t.Errorf("image inspect: %q, want ID %s", got, id)
	}
	if out := d.dok("images", "--filter", "reference=alpine*", "--format", "{{.Repository}}:{{.Tag}}"); out != "alpine:3.20\n" {
		t.Errorf("images --filter: %q", out)
	}
	if out := d.dok("history", "-q", img); !strings.HasPrefix(out, strings.TrimPrefix(id, "sha256:")[:12]) {
		t.Errorf("history: %q", out)
	}

	d.dok("run", "-d", "--name", "user", img, "sleep", "600")
	if r := d.docker1("rmi", img); r.code == 0 || !strings.Contains(r.stderr, "used by container") {
		t.Errorf("rmi of an image in use: %+v", r)
	}
	d.dok("rm", "-f", "user")

	dir := t.TempDir()
	archive := filepath.Join(dir, "a.tar")
	d.dok("save", "-o", archive, img)
	d.dok("rmi", img, there)
	if out := d.dok("load", "-i", archive); !strings.Contains(out, "Loaded image: alpine:3.20") {
		t.Errorf("load: %q", out)
	}
	if d.imageID(img) != id {
		t.Errorf("loaded as %s, want %s", d.imageID(img), id)
	}
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := d.dockerIn(tarOfFirstLayer(t, archive), "import", "-", "imported:1")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "sha256:") {
		t.Errorf("import: %+v", r)
	}

	ctx := buildDir(t, map[string]string{
		"Dockerfile":    "FROM " + img + " AS base\nARG GREETING=hi\nCOPY hello.txt /hello.txt\nRUN echo \"$GREETING\" > /greet\nFROM base AS final\nCMD [\"cat\", \"/greet\", \"/hello.txt\"]\n",
		"hello.txt":     "from the context\n",
		"secret.txt":    "kept out\n",
		".dockerignore": "secret.txt\n",
	})
	out := d.dok("build", "-t", "built:1", "--build-arg", "GREETING=hey", "--target", "final", ctx)
	if !strings.Contains(out, "Successfully built") || !strings.Contains(out, "Successfully tagged built:1") {
		t.Errorf("build:\n%s", out)
	}
	if got := d.dok("run", "--rm", "built:1"); got != "hey\nfrom the context\n" {
		t.Errorf("run of the build: %q", got)
	}
	if r := d.docker1("run", "--rm", "built:1", "ls", "/secret.txt"); r.code == 0 {
		t.Errorf(".dockerignore let secret.txt in")
	}
	builtID := d.imageID("built:1")
	if again := strings.TrimSpace(d.dok("build", "-q", "-t", "built:1", "--build-arg", "GREETING=hey", "--target", "final", ctx)); again != builtID {
		t.Errorf("rebuilt from the cache as %q, want %s", again, builtID)
	}
	d.ok("build", "-t", "built:cli", "--build-arg", "GREETING=hey", "--target", "final", ctx)
	if cliID := d.imageID("built:cli"); cliID != builtID {
		t.Errorf("runwhp build made %s, the API's %s", cliID, builtID)
	}

	host, uploads := countingRegistry(t)
	d.dok("tag", "built:1", host+"/b/img:1")
	if out := d.dok("push", host+"/b/img:1"); !strings.Contains(out, "1: digest: sha256:") || !strings.Contains(out, "Pushed") {
		t.Errorf("push:\n%s", out)
	}
	n := uploads.Load()
	d.dok("push", host+"/b/img:1")
	if uploads.Load() != n {
		t.Errorf("a second push uploaded %d blobs", uploads.Load()-n)
	}

	auth := basicAuthRegistry(t, "e2e", "secret")
	if r := d.docker1("login", auth, "-u", "e2e", "-p", "wrong"); r.code == 0 {
		t.Errorf("login with a wrong password: %+v", r)
	}
	if out := d.dok("login", auth, "-u", "e2e", "-p", "secret"); !strings.Contains(out, "Login Succeeded") {
		t.Errorf("login: %q", out)
	}
	d.dok("tag", "built:1", auth+"/b/img:1")
	d.dok("push", auth+"/b/img:1")
	// runwhp's own pull finds the credentials docker login stored.
	cmd := command(t, "pull", auth+"/b/img:1")
	cmd.Env = append(cmd.Env, "RUNWHP_ROOT="+t.TempDir(), "DOCKER_CONFIG="+d.config)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("runwhp pull with docker login's credentials: %v\n%s", err, out)
	}
}

// tarOfFirstLayer gives the first layer of a docker save archive, as a
// root file system tar to import.
func tarOfFirstLayer(t *testing.T, archive string) io.Reader {
	t.Helper()
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	files := readTar(t, data)
	var manifest []struct{ Layers []string }
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil || len(manifest) == 0 {
		t.Fatalf("manifest.json: %v", err)
	}
	return bytes.NewReader(files[manifest[0].Layers[0]])
}

// TestDockerNetworksVolumes makes networks and volumes, runs containers on
// them, and publishes a port.
func TestDockerNetworksVolumes(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	d.dok("network", "create", "--label", "k=v", "appnet")
	if out := d.dok("network", "ls", "--format", "{{.Name}} {{.Driver}}"); !strings.Contains(out, "appnet bridge") || !strings.Contains(out, "bridge bridge") {
		t.Errorf("network ls:\n%s", out)
	}
	d.dok("run", "-d", "--name", "db", "--network", "appnet", "--network-alias", "database", img, "sleep", "600")
	if out := d.dok("run", "--rm", "--network", "appnet", img, "sh", "-c", "ping -c1 -W3 database >/dev/null && ping -c1 -W3 db >/dev/null && echo reached"); out != "reached\n" {
		t.Errorf("by alias and name: %q", out)
	}
	if out := d.dok("network", "inspect", "-f", "{{range .Containers}}{{.Name}}{{end}} {{.Labels.k}}", "appnet"); out != "db v\n" {
		t.Errorf("network inspect: %q", out)
	}
	// A running container joins a network and leaves it, as with Docker.
	d.dok("network", "create", "othernet")
	d.dok("network", "connect", "--alias", "db2", "othernet", "db")
	if out := d.dok("run", "--rm", "--network", "othernet", img, "sh", "-c", "ping -c1 -W3 db2 >/dev/null && echo reached"); out != "reached\n" {
		t.Errorf("by its alias on a network joined live: %q", out)
	}
	if out := d.dok("exec", "db", "sh", "-c", "ls /sys/class/net | tr '\\n' ' '"); out != "eth0 eth1 lo " {
		t.Errorf("interfaces after a live connect: %q", out)
	}
	if out := d.dok("inspect", "-f", "{{len .NetworkSettings.Networks}} {{.NetworkSettings.Networks.othernet.IPAddress}}", "db"); !strings.HasPrefix(out, "2 172.") {
		t.Errorf("inspect after a live connect: %q", out)
	}
	if r := d.docker1("network", "connect", "othernet", "db"); r.code == 0 || !strings.Contains(r.stderr, "already exists in network othernet") {
		t.Errorf("connect twice: %+v", r)
	}
	d.dok("network", "disconnect", "othernet", "db")
	if out := d.dok("exec", "db", "sh", "-c", "ls /sys/class/net | tr '\\n' ' '"); out != "eth0 lo " {
		t.Errorf("interfaces after a live disconnect: %q", out)
	}
	if r := d.docker1("network", "disconnect", "othernet", "db"); r.code == 0 || !strings.Contains(r.stderr, "is not connected to network othernet") {
		t.Errorf("disconnect twice: %+v", r)
	}
	d.dok("network", "rm", "othernet")
	if r := d.docker1("network", "rm", "appnet"); r.code == 0 {
		t.Errorf("removed a network in use")
	}
	d.dok("create", "--name", "joiner", "--network", "none", img, "true")
	d.dok("rm", "-f", "db", "joiner")
	d.dok("network", "rm", "appnet")
	d.dok("network", "create", "spare")
	if out := d.dok("network", "prune", "-f"); !strings.Contains(out, "spare") {
		t.Errorf("network prune: %q", out)
	}

	// docker network create's options, as Docker's default IPAM and bridge
	// driver take them.
	d.dok("network", "create", "--subnet", "10.145.0.0/24", "--gateway", "10.145.0.254", "--ip-range", "10.145.0.128/25",
		"--aux-address", "a=10.145.0.128", "--internal", "-o", "com.docker.network.driver.mtu=1400", "opts")
	if out := d.dok("network", "inspect", "-f", `{{range .IPAM.Config}}{{.Subnet}} {{.IPRange}} {{.Gateway}} {{.AuxAddress}}{{end}} {{.Internal}} {{index .Options "com.docker.network.driver.mtu"}}`, "opts"); out != "10.145.0.0/24 10.145.0.128/25 10.145.0.254 map[a:10.145.0.128] true 1400\n" {
		t.Errorf("network inspect opts: %q", out)
	}
	if out := d.dok("run", "--rm", "--network", "opts", img, "sh", "-c", "cat /sys/class/net/eth0/mtu; ip -4 -o addr show eth0 | grep -o 'inet [0-9.]*'; ip route | grep -q default || echo no route"); out != "1400\ninet 10.145.0.129\nno route\n" {
		t.Errorf("a container on opts: %q", out)
	}
	if r := d.docker1("network", "create", "--subnet", "10.145.0.0/16", "overlap"); r.code == 0 || !strings.Contains(r.stderr, "Pool overlaps with other one on this address space") {
		t.Errorf("an overlapping subnet: %+v", r)
	}
	d.dok("network", "rm", "opts")

	d.dok("volume", "create", "--label", "k=v", "data")
	if out := d.dok("volume", "inspect", "-f", "{{.Name}} {{.Driver}} {{.Labels.k}}", "data"); out != "data local v\n" {
		t.Errorf("volume inspect: %q", out)
	}
	d.dok("run", "--rm", "-v", "data:/data", img, "sh", "-c", "echo kept > /data/f")
	if out := d.dok("run", "--rm", "-v", "data:/data", img, "cat", "/data/f"); out != "kept\n" {
		t.Errorf("volume content: %q", out)
	}
	if out := d.dok("volume", "ls", "-q", "--filter", "label=k=v"); out != "data\n" {
		t.Errorf("volume ls: %q", out)
	}
	d.dok("volume", "rm", "data")
	d.dok("volume", "create", "spare")
	if out := d.dok("volume", "prune", "-a", "-f"); !strings.Contains(out, "spare") {
		t.Errorf("volume prune -a: %q", out)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	d.dok("run", "-d", "--name", "web", "-p", fmt.Sprintf("%d:80", port), img, "sh", "-c", "while true; do echo served | nc -l -p 80; done")
	if out := d.dok("port", "web"); !strings.Contains(out, fmt.Sprintf("80/tcp -> 127.0.0.1:%d", port)) {
		t.Errorf("port: %q", out)
	}
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && got == ""; time.Sleep(200 * time.Millisecond) {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			c.SetDeadline(time.Now().Add(2 * time.Second))
			got, _ = bufio.NewReader(c).ReadString('\n')
			c.Close()
		}
	}
	if got != "served\n" {
		t.Errorf("published port gave %q", got)
	}

	// Random host ports, with -p PORT and with -P over the image's and
	// --expose's ports, as docker port and inspect report them.
	d.dok("run", "-d", "--name", "rand", "-p", "80", "--expose", "9000", "-P", img, "sh", "-c",
		"nc -lk -p 9000 -e echo nine & while true; do echo served | nc -l -p 80; done")
	addr := firstAddr(d.dok("port", "rand", "80"))
	if !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
		t.Fatalf("port rand 80: %q", addr)
	}
	if out := d.dok("port", "rand"); !strings.Contains(out, "80/tcp -> "+addr) || !strings.Contains(out, "9000/tcp -> 127.0.0.1:") {
		t.Errorf("port rand: %q", out)
	}
	got = ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && got == ""; time.Sleep(200 * time.Millisecond) {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			c.SetDeadline(time.Now().Add(2 * time.Second))
			got, _ = bufio.NewReader(c).ReadString('\n')
			c.Close()
		}
	}
	if got != "served\n" {
		t.Errorf("random port %s gave %q", addr, got)
	}
	var insp []struct {
		Config     struct{ ExposedPorts map[string]any }
		HostConfig struct {
			PublishAllPorts bool
			PortBindings    map[string][]struct{ HostIp, HostPort string }
		}
		NetworkSettings struct {
			Ports map[string][]struct{ HostIp, HostPort string }
		}
	}
	if err := json.Unmarshal([]byte(d.dok("inspect", "rand")), &insp); err != nil || len(insp) != 1 {
		t.Fatalf("inspect rand: %v", err)
	}
	if b := insp[0].HostConfig.PortBindings["80/tcp"]; len(b) != 1 || b[0].HostPort != "" {
		t.Errorf("PortBindings %+v: want 80/tcp asked for with no host port", insp[0].HostConfig.PortBindings)
	}
	if p := insp[0].NetworkSettings.Ports["80/tcp"]; len(p) != loopbacks() || "127.0.0.1:"+p[0].HostPort != addr {
		t.Errorf("Ports %+v: want 80/tcp at %s", insp[0].NetworkSettings.Ports, addr)
	}
	if _, ok := insp[0].Config.ExposedPorts["9000/tcp"]; !ok {
		t.Errorf("ExposedPorts %v", insp[0].Config.ExposedPorts)
	}

	// A UDP port, which busybox's nc answers.
	d.dok("run", "-d", "--name", "udp", "-p", "9999/udp", img, "sh", "-c", udpPonger)
	uaddr := firstAddr(d.dok("port", "udp", "9999/udp"))
	if !strings.HasPrefix(uaddr, "127.0.0.1:") || strings.HasSuffix(uaddr, ":0") {
		t.Fatalf("port udp 9999/udp: %q", uaddr)
	}
	if got := askUDP(t, uaddr, "ping\n"); !strings.HasPrefix(got, "pong\n") {
		t.Errorf("UDP port %s answered %q", uaddr, got)
	}
	insp = nil
	if err := json.Unmarshal([]byte(d.dok("inspect", "udp")), &insp); err != nil || len(insp) != 1 {
		t.Fatalf("inspect udp: %v", err)
	}
	if p := insp[0].NetworkSettings.Ports["9999/udp"]; len(p) != loopbacks() || "127.0.0.1:"+p[0].HostPort != uaddr {
		t.Errorf("Ports %+v: want 9999/udp at %s", insp[0].NetworkSettings.Ports, uaddr)
	}
	if _, ok := insp[0].HostConfig.PortBindings["9999/udp"]; !ok {
		t.Errorf("PortBindings %+v", insp[0].HostConfig.PortBindings)
	}
}

// TestDockerSystem shows stats, disk use and events, prunes, and has the
// API and runwhp's own commands see the same containers, through a
// restart of the server.
func TestDockerSystem(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	d.dok("run", "-d", "--name", "busy", img, "sh", "-c", "while true; do :; done")
	if out := d.dok("stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}} {{.PIDs}}", "busy"); !strings.HasPrefix(out, "busy ") || strings.HasPrefix(strings.Fields(out)[1], "0.00") {
		t.Errorf("stats: %q", out)
	}
	if out := d.dok("system", "df"); !strings.Contains(out, "Images") || !strings.Contains(out, "Containers") {
		t.Errorf("system df:\n%s", out)
	}
	// Made by runwhp, seen by the API; made by the API, seen by runwhp.
	d.ok(keepArgs("-d", "--name", "native", img, "sleep", "600")...)
	if out := d.dok("ps", "--format", "{{.Names}}", "--filter", "name=native"); out != "native\n" {
		t.Errorf("docker ps of runwhp's container: %q", out)
	}
	if out := d.ok("list", "-q").stdout; len(lines(out)) != 2 {
		t.Errorf("runwhp list: %q", out)
	}
	// The server stops; the containers go on, and it serves them again.
	d.ok("docker-api", "stop", "--pipe", d.pipe)
	if r := d.docker1("ps"); r.code == 0 {
		t.Errorf("docker ps with the server stopped: %+v", r)
	}
	d.ok("docker-api", "start", "--pipe", d.pipe)
	if out := d.dok("ps", "--format", "{{.Names}}"); !strings.Contains(out, "busy") || !strings.Contains(out, "native") {
		t.Errorf("after the server's restart: %q", out)
	}
	d.dok("rm", "-f", "busy", "native")
	d.dok("run", "--name", "done", img, "true")
	if out := d.dok("system", "prune", "-f"); !strings.Contains(out, "Deleted Containers") {
		t.Errorf("system prune:\n%s", out)
	}
}

// TestDockerAPIShapes compares the keys of runwhp's answers with Docker
// 29.10's, as captured in cmd\runwhp\testdata\dockerapi\docker29: a key
// Docker gives that runwhp does not is a client's field gone missing.
func TestDockerAPIShapes(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	d.dok("network", "create", "--label", "k=v", "shape-net")
	d.dok("volume", "create", "--label", "k=v", "shape-vol")
	d.dok("run", "-d", "--name", "shape-run", "--label", "k=v", "--network", "shape-net", "-p", "127.0.0.1:"+freePort(t)+":80",
		"-v", "shape-vol:/data", "--health-cmd", "true", "--health-interval", "1s", img, "sleep", "600")
	d.docker1("run", "--name", "shape-exit", img, "sh", "-c", "exit 3")
	d.dok("run", "-d", "--name", "shape-ports", "-p", "80", "--expose", "9000", "-P", img, "sh", "-c", "sleep 1000 & exec sleep 999")
	// A build, for the build cache system df lists.
	d.dok("build", "-q", "-t", "shape-built", buildDir(t, map[string]string{"Dockerfile": "FROM " + img + "\nRUN echo > /built\n"}))
	time.Sleep(2 * time.Second)

	// Keys runwhp leaves out, and why: features it has not, and Docker's
	// own machinery.
	absent := map[string]bool{
		// The storage driver's data, and image descriptors: runwhp keeps
		// ext4 layers, and no manifests.
		"GraphDriver": true, "Storage": true, "ImageManifestDescriptor": true, "Descriptor": true, "Manifests": true, "Identity": true,
		// What only a daemon with containerd, swarm or plugins has.
		"ContainerdCommit": true, "RuncCommit": true, "InitCommit": true, "Containerd": true, "RegistryConfig": true,
		"GenericResources": true, "DefaultAddressPools": true, "FirewallBackend": true, "DiscoveredDevices": true,
		"NRI": true, "Swarm.": true, "ProductLicense": true, "SystemStatus": true, "CDISpecDirs": true,
		"HostConfig.Annotations": true,
		// The guest's cgroup statistics, of which runwhp's stats give the
		// memory used and cached alone.
		"memory_stats.stats.": true, "pids_stats.limit": true,
		// Sizes that are 0 here, which the types leave out.
		"BuildCacheUsage.Reclaimable": true, "BuildCacheUsage.TotalSize": true, "ImageUsage.Reclaimable": true,
		"VolumeUsage.Reclaimable": true,
		// A misspelt key of Docker's own, " Parents".
		"BuildCacheUsage.Items[]. Parents": true, "BuildCache[]. Parents": true,
		// Docker Hub's alpine has arm variants; the mirror has linux/amd64
		// alone.
		"Platforms[].variant": true,
	}
	skip := func(k string) bool {
		for p := range absent {
			if k == p || strings.HasPrefix(k, p+".") || strings.HasPrefix(k, p+"[]") || strings.HasPrefix(k, p) && strings.HasSuffix(p, ".") {
				return true
			}
		}
		return false
	}
	for _, tc := range []struct{ fixture, path string }{
		{"version.json", "/version"},
		{"info.json", "/info"},
		{"container-running.json", "/containers/shape-run/json"},
		{"container-exited.json", "/containers/shape-exit/json"},
		{"containers.json", "/containers/json?all=1"},
		{"stats.json", "/containers/shape-run/stats?stream=0&one-shot=1"},
		{"images.json", "/images/json"},
		{"image.json", "/images/alpine:3.20/json"},
		{"history.json", "/images/alpine:3.20/history"},
		{"network.json", "/networks/shape-net"},
		{"networks.json", "/networks"},
		{"volume.json", "/volumes/shape-vol"},
		{"df.json", "/system/df"},
		{"top.json", "/containers/shape-ports/top"},
		{"top-aux.json", "/containers/shape-ports/top?ps_args=aux"},
		{"container-ports.json", "/containers/shape-ports/json"},
		{"distribution.json", "/distribution/" + mirrored(t, alpine) + "/json"},
	} {
		data, err := os.ReadFile(filepath.Join("..", "..", "cmd", "runwhp", "testdata", "dockerapi", "docker29", tc.fixture))
		if err != nil {
			t.Fatal(err)
		}
		var want, got any
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatalf("%s: %v", tc.fixture, err)
		}
		d.get(tc.path, &got)
		have := map[string]bool{}
		for _, k := range jsonKeys(got, "") {
			have[k] = true
		}
		var missing []string
		for _, k := range jsonKeys(want, "") {
			if !have[k] && !skip(k) && !strings.Contains(k, "Labels.") && !strings.Contains(k, "Options.") &&
				!strings.Contains(k, "Networks.") && !strings.Contains(k, "Ports.") && !strings.Contains(k, "ExposedPorts.") &&
				!strings.Contains(k, "Runtimes.") && !strings.Contains(k, "Containers.") && !strings.Contains(k, "Subnets.") &&
				!strings.Contains(k, "Volumes.") && !strings.Contains(k, "networks.") && !strings.Contains(k, ".Details.") {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			t.Errorf("%s: runwhp's answer lacks Docker's keys:\n  %s", tc.path, strings.Join(missing, "\n  "))
		}
	}
}

// jsonKeys lists the keys of a JSON value, dotted, with [] for an array's
// elements, all of them merged.
func jsonKeys(v any, prefix string) []string {
	var out []string
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			p := prefix + k
			out = append(out, p)
			out = append(out, jsonKeys(e, p+".")...)
		}
	case []any:
		seen := map[string]bool{}
		for _, e := range x {
			for _, k := range jsonKeys(e, strings.TrimSuffix(prefix, ".")+"[].") {
				if !seen[k] {
					seen[k] = true
					out = append(out, k)
				}
			}
		}
	}
	return out
}

// readTar reads a tar's regular files, by name.
func readTar(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("reading the tar: %v", err)
		}
		if hdr.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			out[hdr.Name] = b
		}
	}
}

func fmtIntPtr(p *int) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}
