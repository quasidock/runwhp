//go:build windows

package e2e

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
)

// TestComposeTopStats lists the processes of a project's running
// containers, and what they use, as Docker Compose does.
func TestComposeTopStats(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2ets
services:
  w: {image: "%ALPINE%", init: true, command: [sleep, 1d], scale: 2}
  d: {image: "%ALPINE%", init: true, command: [sleep, 2d]}
`)})
	p.ok("up", "-d")
	top := p.ok("top").stdout
	for _, want := range []string{"SERVICE  #   UID", "\nd        1   root", "\nw        1   root", "\nw        2   root", "sleep 1d\n", "sleep 2d\n"} {
		if !strings.Contains(top, want) {
			t.Errorf("top lacks %q:\n%s", want, top)
		}
	}
	if out := p.ok("top", "d").stdout; strings.Contains(out, "sleep 1d") || !strings.Contains(out, "sleep 2d") {
		t.Errorf("top d:\n%s", out)
	}

	table := p.ok("stats", "--no-stream").stdout
	if !strings.HasPrefix(table, "CONTAINER ID   NAME") || strings.Count(table, "\n") != 4 {
		t.Errorf("stats --no-stream:\n%s", table)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(p.ok("stats", "--no-stream", "--format", "json").stdout), "\n") {
		var row struct{ Name, ID, Container, MemUsage, PIDs string }
		if err := json.Unmarshal([]byte(line), &row); err != nil || len(row.ID) != 12 || len(row.Container) != 64 || row.PIDs == "0" {
			t.Errorf("stats json line %q: %v", line, err)
		}
		names = append(names, row.Name)
	}
	if strings.Join(names, " ") != "e2ets-d-1 e2ets-w-1 e2ets-w-2" {
		t.Errorf("stats json names: %v", names)
	}
	p.ok("stop", "d")
	if out := p.ok("stats", "--no-stream", "-a", "--no-trunc").stdout; !regexp.MustCompile(`(?m)^[0-9a-f]{64}   e2ets-d-1 +0\.00% +0B / 0B +0\.00% +0B / 0B +0B / 0B +0$`).MatchString(out) {
		t.Errorf("stats -a --no-trunc, d stopped:\n%s", out)
	}
	if out := p.ok("stats", "--no-stream", "--aggregate").stdout; !regexp.MustCompile(`(?m)^PROJECT +CONTAINERS +CPU %.*\ne2ets +2 +`).MatchString(out) {
		t.Errorf("stats --aggregate:\n%s", out)
	}
	if out := p.ok("stats", "--no-stream", "--format", "table {{.Name}}\t{{.PIDs}}", "w").stdout; !regexp.MustCompile(`^NAME +PIDS\ne2ets-w-1 +[1-9]`).MatchString(out) {
		t.Errorf("stats with a template:\n%s", out)
	}
	if r := p.run("stats", "--no-stream", "--aggregate", "--format", "{{.Name}}"); r.code != 1 || !strings.Contains(r.stderr, "not templates") {
		t.Errorf("stats --aggregate with a template: %+v", r)
	}
}

// TestComposeCp copies files into a service's containers and out of one,
// tars both ways, with --index, --all and stopped containers.
func TestComposeCp(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{
		"compose.yaml": composeFile(t, `name: e2ecp
services:
  ws: {image: "%ALPINE%", init: true, command: [sleep, 1d], scale: 2}
`),
		"a.txt": "all\n", "b.txt": "second\n", "e.txt": "oneoff\n", "f.txt": "stopped\n",
	})
	p.ok("up", "-d")
	cat := func(index int, path string) string {
		t.Helper()
		return p.run("exec", "-T", "--index", strconv.Itoa(index), "ws", "cat", path).stdout
	}
	p.ok("cp", "a.txt", "ws:/a.txt")
	if cat(1, "/a.txt") != "all\n" || cat(2, "/a.txt") != "all\n" {
		t.Errorf("cp to ws: %q %q", cat(1, "/a.txt"), cat(2, "/a.txt"))
	}
	p.ok("cp", "--index", "2", "b.txt", "ws:/b.txt")
	if cat(1, "/b.txt") != "" || cat(2, "/b.txt") != "second\n" {
		t.Errorf("cp --index 2: %q %q", cat(1, "/b.txt"), cat(2, "/b.txt"))
	}
	p.ok("exec", "-T", "--index", "2", "ws", "sh", "-c", "echo from two > /two.txt")
	p.ok("cp", "--index", "2", "ws:/two.txt", "out.txt")
	if b, _ := os.ReadFile(filepath.Join(p.dir, "out.txt")); string(b) != "from two\n" {
		t.Errorf("cp from w --index 2: %q", b)
	}
	if r := p.run("cp", "ws:/two.txt", "none.txt"); r.code == 0 {
		t.Errorf("cp from w took the second container, not the first: %+v", r)
	}

	// A tar out, and one in to every container.
	r := p.ok("cp", "ws:/a.txt", "-")
	if hdr, data := firstTarFile(t, r.stdout); hdr != "a.txt" || data != "all\n" {
		t.Errorf("cp to -: %q %q", hdr, data)
	}
	var in bytes.Buffer
	tw := tar.NewWriter(&in)
	tw.WriteHeader(&tar.Header{Name: "c.txt", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg})
	tw.Write([]byte("tar\n"))
	tw.Close()
	cmd := p.command("cp", "-", "ws:/tmp")
	cmd.Stdin = &in
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cp - ws:/tmp: %v\n%s", err, out)
	}
	if cat(1, "/tmp/c.txt") != "tar\n" || cat(2, "/tmp/c.txt") != "tar\n" {
		t.Errorf("cp - to ws: %q %q", cat(1, "/tmp/c.txt"), cat(2, "/tmp/c.txt"))
	}

	// One-offs only with --all.
	p.ok("run", "-d", "--name", "e2ecp-once", "ws", "sleep", "1d")
	p.ok("cp", "e.txt", "ws:/e.txt")
	if r := s.cli("", "exec", "e2ecp-once", "cat", "/e.txt"); r.code == 0 {
		t.Errorf("cp without --all reached the one-off: %+v", r)
	}
	p.ok("cp", "--all", "e.txt", "ws:/e.txt")
	if r := s.cli("", "exec", "e2ecp-once", "cat", "/e.txt"); r.stdout != "oneoff\n" {
		t.Errorf("cp --all: %+v", r)
	}

	// Into a stopped container.
	s.ok("stop", "-t", "0", "e2ecp-ws-2")
	p.ok("cp", "--index", "2", "f.txt", "ws:/f.txt")
	s.ok("start", "e2ecp-ws-2")
	if got := cat(2, "/f.txt"); got != "stopped\n" {
		t.Errorf("cp into stopped w-2: %q", got)
	}

	for _, tc := range []struct{ args, want string }{
		{"ws:/a ws:/b", "copying between services is not supported"},
		{"a.txt b.txt", "unknown copy direction"},
		{"--index 5 a.txt ws:/x", `service "ws" is not running container #5`},
	} {
		if r := p.run(append([]string{"cp"}, strings.Fields(tc.args)...)...); r.code != 1 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("cp %s: %+v", tc.args, r)
		}
	}
}

// firstTarFile is the name and content of a tar's first file.
func firstTarFile(t *testing.T, s string) (string, string) {
	t.Helper()
	tr := tar.NewReader(strings.NewReader(s))
	h, err := tr.Next()
	if err != nil {
		t.Fatalf("tar: %v", err)
	}
	data, _ := io.ReadAll(tr)
	return h.Name, string(data)
}

// TestComposeAttachExportCommit attaches to a service's container, writes
// out its files, and makes an image of it.
func TestComposeAttachExportCommit(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2eaec
services:
  s:
    image: "%ALPINE%"
    stdin_open: true
    init: true
    command: ["sh", "-c", "echo made > /made.txt; echo ready; while read l; do echo got $$l; done"]
`)})
	p.ok("up", "-d")
	for deadline := time.Now().Add(15 * time.Second); !strings.Contains(p.ok("logs", "s").stdout, "ready"); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("s never got ready")
		}
	}
	// Attach's runwhp-compose.exe child holds the pipes too: kill the tree.
	cmd := p.command("attach", "s")
	cmd.Stdin = strings.NewReader("hello\n")
	b := startBackground(t, cmd)
	b.waitOutput("got hello\n", 15*time.Second)
	b.kill()
	<-b.done
	if r := p.run("attach", "--index", "2", "s"); r.code != 1 || !strings.Contains(r.stderr, `service "s" is not running container #2`) {
		t.Errorf("attach --index 2: %+v", r)
	}

	p.ok("export", "-o", "s.tar", "s")
	f, err := os.Open(filepath.Join(p.dir, "s.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	found := false
	for tr := tar.NewReader(f); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if strings.TrimPrefix(h.Name, "./") == "made.txt" {
			data, _ := io.ReadAll(tr)
			found = string(data) == "made\n"
		}
	}
	if !found {
		t.Error("export's tar lacks /made.txt")
	}
	// To stdout, which is not a console here.
	if r := p.run("export", "s"); r.code != 0 {
		t.Errorf("export to stdout: exit %d, %q", r.code, r.stderr)
	} else if name, _ := firstTarFile(t, r.stdout); name == "" {
		t.Error("export to stdout: no tar")
	}

	r := p.ok("commit", "-m", "by e2e", "s", "e2eaec/img:1")
	if !strings.Contains(r.stderr, " e2eaec-s-1 Committed as sha256:") {
		t.Errorf("commit: %+v", r)
	}
	if out := s.ok("run", "--rm", "e2eaec/img:1", "cat", "/made.txt").stdout; out != "made\n" {
		t.Errorf("the committed image: %q", out)
	}
}

// TestComposeWait waits for a service's containers to stop, and takes the
// project down with --down-project.
func TestComposeWait(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2ewt
services:
  quick: {image: "%ALPINE%", command: [sh, -c, "sleep 1; exit 3"]}
  long: {image: "%ALPINE%", init: true, command: [sleep, 1d]}
`)})
	p.ok("up", "-d")
	// ps gives the short ID; wait prints the whole one.
	id := p.ids()["e2ewt-quick-1"]
	r := p.run("wait", "quick")
	if m := regexp.MustCompile(`^container "([0-9a-f]{64})" exited with status code 3\n$`).FindStringSubmatch(r.stdout); r.code != 3 || m == nil || id == "" || !strings.HasPrefix(m[1], id) {
		t.Errorf("wait quick: %+v", r)
	}
	if r := p.run("wait"); r.code == 0 {
		t.Errorf("wait without a service: %+v", r)
	}
	p.ok("up", "-d")
	r = p.run("wait", "--down-project", "quick")
	if r.code != 3 || !strings.Contains(r.stderr, " Container e2ewt-long-1 Removed ") {
		t.Errorf("wait --down-project: %+v", r)
	}
	if ids := p.ids(); len(ids) != 0 {
		t.Errorf("left after --down-project: %v", ids)
	}
	if r := p.run("wait", "quick"); r.code != 1 || !strings.Contains(r.stderr, `no containers for project "e2ewt"`) {
		t.Errorf("wait with none: %+v", r)
	}
}

// TestComposeScaleCommand scales services up and down without making the
// others again.
func TestComposeScaleCommand(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2escl
services:
  w: {image: "%ALPINE%", init: true, command: [sleep, 1d], depends_on: [dep]}
  dep: {image: "%ALPINE%", init: true, command: [sleep, 1d]}
  other: {image: "%ALPINE%", init: true, command: [sleep, 1d]}
`)})
	p.ok("up", "-d")
	before := p.ids()
	p.ok("scale", "w=3")
	ids := p.ids()
	if len(ids) != 5 || ids["e2escl-other-1"] != before["e2escl-other-1"] || ids["e2escl-w-1"] != before["e2escl-w-1"] {
		t.Errorf("after scale w=3: %v, before %v", ids, before)
	}
	r := p.ok("scale", "w=1", "other=2")
	if !strings.Contains(r.stderr, " Container e2escl-w-3 Removed ") || !strings.Contains(r.stderr, " Container e2escl-other-2 Started ") {
		t.Errorf("scale w=1 other=2:\n%s", r.stderr)
	}
	p.ok("stop", "dep")
	p.ok("scale", "--no-deps", "w=2")
	if out := p.ok("ps", "--services").stdout; strings.Contains(out, "dep") {
		t.Errorf("scale --no-deps started dep:\n%s", out)
	}
	for _, tc := range []struct{ arg, want string }{
		{"nosuch=2", "no such service: nosuch"},
		{"w=x", "invalid scale specifier: can't parse replica value as int: w=x"},
		{"w", "invalid scale specifier: w"},
	} {
		if r := p.run("scale", tc.arg); r.code != 1 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("scale %s: %+v", tc.arg, r)
		}
	}
}

// TestComposeVolumes lists the project's volumes, and those a service's
// running containers mount.
func TestComposeVolumes(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2evol
services:
  a: {image: "%ALPINE%", init: true, command: [sleep, 1d], volumes: [one:/one]}
  b: {image: "%ALPINE%", init: true, command: [sleep, 1d], volumes: [two:/two]}
volumes:
  one: {}
  two: {labels: {tier: data}}
`)})
	p.ok("up", "-d")
	if out := p.ok("volumes").stdout; out != "DRIVER    VOLUME NAME\nlocal     e2evol_one\nlocal     e2evol_two\n" {
		t.Errorf("volumes:\n%s", out)
	}
	if out := p.ok("volumes", "-q", "b").stdout; out != "e2evol_two\n" {
		t.Errorf("volumes -q b: %q", out)
	}
	var v map[string]string
	if err := json.Unmarshal([]byte(p.ok("volumes", "--format", "json", "b").stdout), &v); err != nil ||
		v["Name"] != "e2evol_two" || v["Driver"] != "local" || !strings.Contains(v["Labels"], "tier=data") {
		t.Errorf("volumes --format json b: %v %v", v, err)
	}
	p.ok("stop", "a")
	if out := p.ok("volumes", "-q", "a").stdout; out != "" {
		t.Errorf("volumes of a, stopped: %q", out)
	}
	if r := p.run("volumes", "nosuch"); r.code != 1 || !strings.Contains(r.stderr, "no such service: nosuch") {
		t.Errorf("volumes nosuch: %+v", r)
	}
}

// TestComposeEvents follows what happens to a project's containers.
func TestComposeEvents(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2eev
services:
  d: {image: "%ALPINE%", init: true, command: [sleep, 1d]}
  o: {image: "%ALPINE%", init: true, command: [sleep, 1d]}
`)})
	p.ok("up", "-d")
	since := time.Now()
	jsonCmd := p.command("events", "--json", "--since", strconv.FormatInt(since.Unix(), 10))
	textCmd := p.command("events", "o")
	jb, tb := startBackground(t, jsonCmd), startBackground(t, textCmd)
	js, text := &jb.stdout, &tb.stdout
	type event struct {
		Time       time.Time
		Type       string
		Service    string
		ID         string
		Action     string
		Attributes map[string]string
	}
	// waitEvent waits for the nth event of service's action, and gives it
	// with when it came.
	waitEvent := func(service, action string) (event, time.Time) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			for _, line := range strings.Split(js.String(), "\n") {
				var e event
				if json.Unmarshal([]byte(line), &e) == nil && e.Service == service && e.Action == action && !e.Time.Before(since) {
					return e, time.Now()
				}
			}
		}
		t.Fatalf("no %s event of %s:\n%s", action, service, js.String())
		return event{}, time.Time{}
	}
	var lat []time.Duration
	for _, step := range []struct{ cmd, action string }{{"stop", "die"}, {"start", "start"}, {"pause", "pause"}, {"unpause", "unpause"}} {
		p.ok(step.cmd, "d")
		e, came := waitEvent("d", step.action)
		lat = append(lat, came.Sub(e.Time))
		if e.Type != "container" || len(e.ID) != 64 || e.Attributes["name"] != "e2eev-d-1" || e.Attributes["image"] == "" ||
			e.Attributes["com.docker.compose.service"] != "" {
			t.Errorf("%s event: %+v", step.action, e)
		}
		since = e.Time
	}
	t.Logf("latencies: %v", lat)
	// All but one: the machine's disk may stand still for longer once.
	slices.Sort(lat)
	if l := lat[len(lat)-2]; l > 2*time.Second {
		t.Errorf("events came %v after they happened", lat)
	}
	p.ok("restart", "o")
	waitOutput(t, text, " container start ")
	line := regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{6} container (die|start) [0-9a-f]{64} \((exitCode=\d+, )?image=[^,]+, name=e2eev-o-1\)$`)
	for _, l := range strings.Split(strings.TrimSpace(text.String()), "\n") {
		if l != "" && !line.MatchString(l) {
			t.Errorf("events o: line %q", l)
		}
	}
	if strings.Contains(text.String(), "e2eev-d-1") {
		t.Errorf("events o shows d's:\n%s", text.String())
	}
	for _, b := range []*bgCommand{jb, tb} {
		if code := b.interrupt(); code != 130 {
			t.Errorf("events: exit %d after Ctrl+C", code)
		}
	}

	// --since replays what the states show; --until ends it. Unix seconds
	// would cut off d's start, should it be less than a second old.
	r := p.run("events", "--since", "10m", "--until", time.Now().Format(time.RFC3339Nano), "d")
	if r.code != 0 || !strings.Contains(r.stdout, " container start ") || strings.Contains(r.stdout, "e2eev-o-1") {
		t.Errorf("events --since --until: %+v", r)
	}
}

// TestComposePublish publishes a project to a registry, and runs it from
// there with -f oci://, and from an include.
func TestComposePublish(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	host := strings.Replace(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1", "localhost", 1)
	p := newComposeProject(t, s, map[string]string{
		"compose.yaml": composeFile(t, `services:
  web:
    image: "%ALPINE%"
    env_file: [web.env]
    extends: {file: base.yaml, service: base}
    environment: {PASSWORD: hunter2, GREETING: "${GREETING:-hi}"}
`),
		"base.yaml": "services:\n  base:\n    command: [sh, -c, \"echo $$FROM_ENV $$GREETING; exec sleep 1d\"]\n",
		"web.env":   "FROM_ENV=from-env-file\n",
	})
	ref := host + "/e2e/app:1"
	r := p.run("-p", "e2epub", "publish", ref)
	if r.code != 130 || !strings.Contains(r.stdout, "you are about to publish env-related declarations") {
		t.Errorf("publish, not answered: %+v", r)
	}
	if r := p.ok("-p", "e2epub", "publish", "-y", "--with-env", ref); !strings.Contains(r.stderr, " "+ref+" published \n") {
		t.Errorf("publish -y: %+v", r)
	}

	// Run from the registry, in a directory of its own.
	q := newComposeProject(t, s, map[string]string{"README": ""})
	oci := "oci://" + ref
	if out := q.ok("-f", oci, "config", "--services").stdout; out != "web\n" {
		t.Errorf("config of %s: %q", oci, out)
	}
	r = q.ok("-f", oci, "-p", "e2epub", "up", "-d", "-y")
	if !strings.Contains(r.stdout, `Your compose stack "`+oci+`" is stored in `) {
		t.Errorf("up -f oci://: %+v", r)
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if out := q.ok("-p", "e2epub", "logs", "web").stdout; strings.Contains(out, "from-env-file hi") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("web from the registry: %q", out)
		}
	}
	q.ok("-p", "e2epub", "down", "-t", "0")
	// Not answered, piped: Docker Compose takes no for yes.
	cmd := q.command("-f", oci, "-p", "e2epub", "up", "-d")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &out, &out, strings.NewReader("\n")
	if err := cmd.Run(); exitCode(err) != 1 || !strings.Contains(out.String(), "GREETING   hi      compose file   no         hi") ||
		!strings.Contains(out.String(), "operation cancelled by user") {
		t.Errorf("up -f oci://, not answered: %v\n%s", err, out.String())
	}

	inc := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, "include: ["+oci+"]\nservices:\n  extra: {image: \"%ALPINE%\"}\n")})
	if out := inc.ok("config", "--services").stdout; out != "extra\nweb\n" && out != "web\nextra\n" {
		t.Errorf("include of %s: %q", oci, out)
	}

	// --app: the images pinned and copied, under an index.
	app := host + "/e2e/app:app"
	p.ok("-p", "e2epub", "publish", "-y", "--with-env", "--app", app)
	if out := q.ok("-f", "oci://"+app, "config", "--images").stdout; !strings.Contains(out, "@sha256:") {
		t.Errorf("images of the --app artifact: %q", out)
	}

	for _, tc := range []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{"compose.yaml": "include: [other.yaml]\nservices: {a: {image: x}}\n", "other.yaml": "services: {b: {image: y}}\n"}, "cannot publish compose file with local includes"},
		{map[string]string{"compose.yaml": "services: {app: {build: .}}\n", "Dockerfile": "FROM scratch\n"}, "only contains a build section for service(s):\n- \"app\""},
	} {
		x := newComposeProject(t, s, tc.files)
		if r := x.run("publish", "-y", host+"/e2e/x:1"); r.code != 1 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("publish of %v: %+v", tc.files, r)
		}
	}
	if r := q.run("-f", "oci://"+host+"/e2e/nope:1", "config"); r.code != 1 || !strings.Contains(r.stderr, `failed to pull OCI resource "`+host+`/e2e/nope:1": `+host+`/e2e/nope:1: not found`) {
		t.Errorf("a missing artifact: %+v", r)
	}
}
