//go:build windows

package e2e

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDockerCLINames runs runwhp's commands with Docker's names beside the
// docker CLI on one store, through runwhp's API: ps, inspect, images,
// network and volume ls, info, version, stats and events print what the
// docker CLI prints for the same templates, rm answers as Docker's, and
// the container, image and system groups take Docker's subcommands.
func TestDockerCLINames(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	d.image(alpine)
	since := strconv.FormatInt(time.Now().Add(-time.Second).Unix(), 10)
	d.dok("run", "-d", "--name", "web", "--label", "tier=a", "-p", "127.0.0.1::80", alpine, "sleep", "120")
	d.dok("create", "--name", "idle", "--label", "tier=b", alpine, "true")
	d.dok("network", "create", "--label", "e2e=1", "pnet")
	d.dok("volume", "create", "--label", "e2e=1", "pvol")

	same := func(runwhpArgs []string, dockerArgs ...string) string {
		t.Helper()
		if dockerArgs == nil {
			dockerArgs = runwhpArgs
		}
		r := d.cli("", runwhpArgs...)
		want := d.dok(dockerArgs...)
		if r.code != 0 || r.stdout != want {
			t.Errorf("runwhp %q: exit %d, stderr %q\n%s\ndocker %q:\n%s", runwhpArgs, r.code, r.stderr, r.stdout, dockerArgs, want)
		}
		return want
	}
	for _, args := range [][]string{
		{"ps", "-a", "--no-trunc", "--format", "{{.ID}} {{.Names}} {{.Image}} {{.Command}} {{.State}} {{.Ports}} {{.Labels}} {{.Mounts}} {{.Networks}} {{.CreatedAt}}"},
		{"ps", "-a", "--format", "table {{.Names}}\t{{.Image}}\t{{.State}}\t{{.Label \"tier\"}}"},
		{"ps", "-aq"},
		{"ps", "-q"},
		{"ps", "-l", "--format", "{{.Names}}"},
		{"ps", "-n", "1", "--format", "{{.Names}}"},
		{"ps", "-a", "--filter", "label=tier=b", "--format", "{{upper .Names}} {{json .Labels}}"},
		{"inspect", "web"},
		{"inspect", "--type", "image", alpine},
		{"inspect", "pnet", "pvol"},
		{"inspect", "-f", "{{.Name}} {{.State.Status}} {{json .Config.Labels}}", "web", "idle"},
		{"network", "ls", "--filter", "label=e2e=1", "--format", "{{.ID}} {{.Name}} {{.Driver}} {{.Scope}} {{.Labels}}"},
		{"volume", "ls", "--format", "{{.Name}} {{.Driver}} {{.Labels}}"},
		{"info", "-f", "{{.ServerVersion}} {{.Containers}} {{.ContainersRunning}} {{.ContainersStopped}} {{.Images}} {{.Driver}} {{.NCPU}} {{.MemTotal}} {{.OSType}} {{json .SecurityOptions}}"},
		{"version", "-f", "{{.Server.Version}} {{.Server.APIVersion}} {{.Server.Os}} {{range .Server.Components}}{{.Name}} {{end}}"},
		{"stats", "--no-stream", "--format", "{{.Name}} {{.Container}}", "web"},
	} {
		same(args)
	}
	// An image of two names has a row for each, in the order docker/cli's
	// map of them gives: any.
	images := []string{"images", "--format", "{{.ID}} {{.Repository}} {{.Tag}} {{.Size}}"}
	sortedLines := func(s string) string {
		lines := strings.Split(s, "\n")
		slices.Sort(lines)
		return strings.Join(lines, "\n")
	}
	if r, want := d.cli("", images...), d.dok(images...); r.code != 0 || sortedLines(r.stdout) != sortedLines(want) {
		t.Errorf("runwhp %q: exit %d, stderr %q\n%s\ndocker:\n%s", images, r.code, r.stderr, r.stdout, want)
	}
	// ps's JSON, but for the fields that tick between the two.
	jsonRows := func(out string) []map[string]any {
		var rows []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("%v: %q", err, line)
			}
			delete(m, "RunningFor")
			delete(m, "Status")
			rows = append(rows, m)
		}
		return rows
	}
	got, want := jsonRows(d.ok("ps", "-a", "--format", "json").stdout), jsonRows(d.dok("ps", "-a", "--format", "json"))
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("ps --format json:\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	// system df: Docker's four rows, and runwhp's kernels after them.
	df := d.ok("system", "df", "--format", "{{.Type}} {{.TotalCount}} {{.Active}}").stdout
	if want := d.dok("system", "df", "--format", "{{.Type}} {{.TotalCount}} {{.Active}}"); !strings.HasPrefix(df, want) || !strings.Contains(df[len(want):], "Kernels ") {
		t.Errorf("system df:\n%s\nwant first\n%s", df, want)
	}

	// Events: what both saw happen to web, by its own times.
	until := strconv.FormatInt(time.Now().Unix()+1, 10)
	time.Sleep(1100 * time.Millisecond)
	events := []string{"events", "--since", since, "--until", until, "-f", "container=web", "-f", "event=create", "-f", "event=start", "--format", "{{.Type}} {{.Action}} {{.Actor.ID}} {{.Actor.Attributes.name}}"}
	if out := same(events); strings.Count(out, "\n") != 2 {
		t.Errorf("events: %q", out)
	}
	if out := d.ok(append([]string{"system"}, events...)...).stdout; strings.Count(out, "\n") != 2 {
		t.Errorf("system events: %q", out)
	}
	if r := d.cli("", "events", "--format", "{{.Status}}"); r.code != 64 || !strings.Contains(r.stderr, "Error parsing format: ") {
		t.Errorf("events --format {{.Status}}: %+v", r)
	}

	// rm, as Docker's.
	if r := d.cli("", "rm", "web"); r.code != 1 || !strings.Contains(r.stderr, `cannot remove container "/web": container is running: stop the container before removing or force remove`) {
		t.Errorf("rm of a running container: %+v", r)
	}
	if r := d.cli("", "rm", "idle", "nosuch"); r.code != 1 || r.stdout != "idle\n" || !strings.Contains(r.stderr, "No such container: nosuch") {
		t.Errorf("rm idle nosuch: %+v", r)
	}
	if r := d.cli("", "inspect", "nosuch"); r.code != 1 || r.stdout != "[]\n" || !strings.Contains(r.stderr, "no such object: nosuch") {
		t.Errorf("inspect nosuch: %+v", r)
	}

	// The groups' Docker subcommands.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"container", "ls", "--format", "{{.Names}}"}, "web\n"},
		{[]string{"container", "inspect", "-f", "{{.Name}}", "web"}, "/web\n"},
		{[]string{"container", "exec", "web", "echo", "in"}, "in\n"},
		{[]string{"container", "port", "web", "80"}, ""},
		{[]string{"container", "stats", "--no-stream", "--format", "{{.Name}}"}, "web\n"},
		{[]string{"image", "inspect", "-f", "{{.Os}}", alpine}, "linux\n"},
		{[]string{"system", "info", "-f", "{{.OSType}}"}, "linux\n"},
		{[]string{"container", "rm", "-f", "web"}, "web\n"},
	} {
		r := d.cli("", c.args...)
		if r.code != 0 || c.want != "" && r.stdout != c.want {
			t.Errorf("runwhp %q: %+v, want %q", c.args, r, c.want)
		}
	}
	if out := d.dok("ps", "-aq"); out != "" {
		t.Errorf("containers left: %q", out)
	}
	pulled := mirrored(t, busybox)
	d.ok("image", "pull", pulled)
	if out := d.dok("images", "--format", "{{.Repository}}:{{.Tag}}"); !slices.Contains(strings.Fields(out), pulled) {
		t.Errorf("image pull: images\n%s", out)
	}
}
