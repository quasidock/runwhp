//go:build windows

package e2e

import (
	"slices"
	"strings"
	"testing"
)

// TestPruneFilters prunes with Docker's filters, through runwhp's CLI on a
// store of the test's own and through the docker CLI on its API: until and
// label pass what Docker's pass, and what Docker refuses is refused before
// anything goes.
func TestPruneFilters(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	img := mirrored(t, alpine)
	s.ok("pull", img)

	// Containers: two stopped ones of the test's, one kept by label!.
	gone := strings.TrimSpace(s.ok(append([]string{"create", "--label", "e2e=prune"}, withFlags([]string{img, "true"})...)...).stdout)
	kept := strings.TrimSpace(s.ok(append([]string{"create", "--label", "e2e=prune", "--label", "keep=yes"}, withFlags([]string{img, "true"})...)...).stdout)
	// Just made, so until=1h passes neither.
	if r := s.ok("container", "prune", "-f", "--filter", "label=e2e=prune", "--filter", "until=1h"); r.stdout != "Total reclaimed space: 0B\n" {
		t.Errorf("container prune until=1h: %q", r.stdout)
	}
	if r := s.cli("", "container", "prune", "-f", "--filter", "until=junk"); r.code != 1 ||
		!strings.Contains(r.stderr, `failed to parse value as time or duration: invalid seconds "junk": invalid syntax`) {
		t.Errorf("container prune until=junk: %+v", r)
	}
	if r := s.cli("", "container", "prune", "-f", "--filter", "before=x"); r.code != 1 || !strings.Contains(r.stderr, "invalid filter 'before'") {
		t.Errorf("container prune before=x: %+v", r)
	}
	r := s.ok("container", "prune", "-f", "--filter", "label=e2e=prune", "--filter", "label!=keep=yes")
	if !strings.HasPrefix(r.stdout, "Deleted Containers:\n"+gone) || strings.Contains(r.stdout, kept) {
		t.Errorf("container prune label!=keep=yes:\n%s", r.stdout)
	}
	if ids := strings.Fields(s.ok("ps", "-aq", "--no-trunc").stdout); !slices.Equal(ids, []string{kept}) {
		t.Errorf("containers left %q, want %s", ids, kept)
	}

	// Images: two of the test's own, labelled; alpine was made in 2024.
	s.ok("commit", "-c", "LABEL tier=a", kept, "e2e-tier:a")
	s.ok("commit", "-c", "LABEL tier=b", kept, "e2e-tier:b")
	s.ok("delete", kept)
	r = s.ok("image", "prune", "-f", "-a", "--filter", "label=tier=a")
	if !strings.Contains(r.stdout, "untagged: e2e-tier:a\n") || strings.Contains(r.stdout, "e2e-tier:b") || strings.Contains(r.stdout, img) {
		t.Errorf("image prune label=tier=a:\n%s", r.stdout)
	}
	r = s.ok("image", "prune", "-f", "-a", "--filter", "until=24h")
	if !strings.Contains(r.stdout, "untagged: "+img+"\n") || strings.Contains(r.stdout, "e2e-tier:b") {
		t.Errorf("image prune until=24h:\n%s", r.stdout)
	}
	if out := s.ok("images", "--format", "{{.Repository}}:{{.Tag}}").stdout; out != "e2e-tier:b\n" {
		t.Errorf("images left: %q", out)
	}
	if r := s.cli("", "image", "prune", "-f", "-a", "--filter", "dangling=true"); r.code != 1 || !strings.Contains(r.stderr, "invalid filter 'dangling=[false true]'") {
		t.Errorf("image prune -a dangling=true: %+v", r)
	}
	// A filter that passes nothing frees nothing.
	if r := s.ok("image", "prune", "-f", "-a", "--filter", "label=nosuch"); r.stdout != "Total reclaimed space: 0B\n" {
		t.Errorf("image prune label=nosuch: %q", r.stdout)
	}

	// Networks and volumes.
	s.ok("network", "create", "--label", "tier=a", "e2e-na")
	s.ok("network", "create", "e2e-nb")
	if r := s.ok("network", "prune", "-f", "--filter", "label=tier=a"); r.stdout != "Deleted Networks:\ne2e-na\n\n" {
		t.Errorf("network prune label=tier=a: %q", r.stdout)
	}
	if r := s.cli("", "network", "prune", "-f", "--filter", "dangling=true"); r.code != 1 || !strings.Contains(r.stderr, "invalid filter 'dangling'") {
		t.Errorf("network prune dangling=true: %+v", r)
	}
	s.ok("volume", "create", "--label", "tier=a", "e2e-va")
	s.ok("volume", "create", "e2e-vb")
	if r := s.ok("volume", "prune", "-f", "-a", "--filter", "label!=tier"); !strings.Contains(r.stdout, "Deleted Volumes:\ne2e-vb\n") || strings.Contains(r.stdout, "e2e-va") {
		t.Errorf("volume prune -a label!=tier: %q", r.stdout)
	}
	if r := s.cli("", "volume", "prune", "-f", "--filter", "until=1h"); r.code != 1 || !strings.Contains(r.stderr, "invalid filter 'until'") {
		t.Errorf("volume prune until=1h: %+v", r)
	}

	// The build cache and system prune.
	if r := s.ok("builder", "prune", "-f", "--filter", "until=24h", "--reserved-space", "1GB"); r.stdout != "Total reclaimed space: 0B\n" {
		t.Errorf("builder prune until=24h: %q", r.stdout)
	}
	if r := s.cli("", "builder", "prune", "-f", "--filter", "id=x"); r.code != 1 || !strings.Contains(r.stderr, "failed to prune build cache") {
		t.Errorf("builder prune id=x: %+v", r)
	}
	if r := s.cli("", "system", "prune", "-f", "--volumes", "--filter", "until=1h"); r.code != 1 || !strings.Contains(r.stderr, `The "until" filter is not supported with "--volumes"`) {
		t.Errorf("system prune --volumes until=1h: %+v", r)
	}
	s.ok("network", "create", "--label", "tier=b", "e2e-nc")
	r = s.ok("system", "prune", "-f", "-a", "--filter", "label=tier=b")
	if !strings.Contains(r.stdout, "Deleted Networks:\ne2e-nc\n") || !strings.Contains(r.stdout, "untagged: e2e-tier:b\n") || strings.Contains(r.stdout, "e2e-nb") {
		t.Errorf("system prune label=tier=b:\n%s", r.stdout)
	}
	if out := s.ok("network", "ls", "--format", "{{.Name}}").stdout; !strings.Contains(out, "e2e-nb\n") {
		t.Errorf("networks left:\n%s", out)
	}

	// The docker CLI, through runwhp's API.
	d := newDockerAPI(t)
	d.image(alpine)
	d.dok("create", "--label", "e2e=prune", alpine, "true")
	if out := d.dok("container", "prune", "-f", "--filter", "label=e2e=prune", "--filter", "until=1h"); out != "Total reclaimed space: 0B\n" {
		t.Errorf("docker container prune until=1h: %q", out)
	}
	if out := d.dok("container", "prune", "-f", "--filter", "label=e2e=prune"); !strings.HasPrefix(out, "Deleted Containers:\n") {
		t.Errorf("docker container prune label: %q", out)
	}
	if out := d.dok("system", "prune", "-f", "--filter", "until=24h"); !strings.Contains(out, "Total reclaimed space:") {
		t.Errorf("docker system prune until=24h: %q", out)
	}
	if r := d.docker1("volume", "prune", "-f", "--filter", "until=1h"); r.code != 1 || !strings.Contains(r.stderr, "invalid filter 'until'") {
		t.Errorf("docker volume prune until=1h: %+v", r)
	}
	if out := d.dok("image", "prune", "-f", "-a", "--filter", "until=24h"); !strings.Contains(out, "untagged: "+alpine) {
		t.Errorf("docker image prune -a until=24h: %q", out)
	}
}

// TestListFilters lists containers with Docker's before, since, publish
// and expose filters, through runwhp's CLI and the docker CLI, and images
// with until and label.
func TestListFilters(t *testing.T) {
	parallel(t)
	first, second, third := newName(t), newName(t), newName(t)
	detached(t, "--name", first, "-p", "127.0.0.1::8080", "--expose", "7000-7001/udp", alpine, "sleep", "60")
	created(t, "--name", second, alpine, "true")
	created(t, "--name", third, "-p", "127.0.0.1::9090", alpine, "true")
	hostPort := portOf(t, first, "8080")

	names := func(args ...string) []string {
		t.Helper()
		r := cli(t, append([]string{"ps", "--format", "{{.Names}}"}, args...)...)
		if r.code != 0 {
			t.Fatalf("ps %q: %+v", args, r)
		}
		var ours []string
		for _, n := range strings.Fields(r.stdout) {
			if n == first || n == second || n == third {
				ours = append(ours, n)
			}
		}
		slices.Sort(ours)
		return ours
	}
	sorted := func(s ...string) []string { slices.Sort(s); return s }
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"-a", "--filter", "since=" + first}, sorted(second, third)},
		{[]string{"-a", "--filter", "before=" + third}, sorted(first, second)},
		{[]string{"-a", "--filter", "since=" + first, "--filter", "before=" + third}, []string{second}},
		{[]string{"-a", "--filter", "publish=" + hostPort}, []string{first}},
		{[]string{"-a", "--filter", "publish=" + hostPort + "/udp"}, nil},
		{[]string{"-a", "--filter", "expose=8080"}, []string{first}},
		{[]string{"-a", "--filter", "expose=7000-7001/udp"}, []string{first}},
		// Only running containers match ports, as Docker's daemon has it.
		{[]string{"-a", "--filter", "expose=9090"}, nil},
		{[]string{"-a", "--filter", "is-task=true"}, nil},
	} {
		if got := names(c.args...); !slices.Equal(got, c.want) {
			t.Errorf("ps %q = %q, want %q", c.args, got, c.want)
		}
	}
	if r := cli(t, "ps", "-a", "--filter", "since=nosuch"); r.code != 1 || !strings.Contains(r.stderr, "No such container: nosuch") {
		t.Errorf("ps since=nosuch: %+v", r)
	}

	// Images by label and by when they were made.
	tag := "e2e-list-" + strings.TrimPrefix(first, "e2e-") + ":1"
	if r := cli(t, "commit", "-c", "LABEL e2e.list="+first, first, tag); r.code != 0 {
		t.Fatalf("commit: %+v", r)
	}
	t.Cleanup(func() { cli(t, "rmi", tag) })
	if r := cli(t, "images", "--filter", "label=e2e.list="+first, "--format", "{{.Repository}}:{{.Tag}}"); r.code != 0 || r.stdout != tag+"\n" {
		t.Errorf("images label: %+v", r)
	}
	if r := cli(t, "images", "--filter", "until=24h", "--format", "{{.Repository}}:{{.Tag}}"); r.code != 0 || strings.Contains(r.stdout, tag) || !strings.Contains(r.stdout, "alpine:3.20") {
		t.Errorf("images until=24h: %+v", r)
	}

	// The docker CLI, through runwhp's API.
	d := newDockerAPI(t)
	d.image(alpine)
	d.dok("run", "-d", "--name", "one", "-p", "127.0.0.1::8080", alpine, "sleep", "60")
	d.dok("create", "--name", "two", alpine, "true")
	if out := d.dok("ps", "-a", "--filter", "since=one", "--format", "{{.Names}}"); out != "two\n" {
		t.Errorf("docker ps since=one: %q", out)
	}
	if out := d.dok("ps", "-a", "--filter", "before=two", "--format", "{{.Names}}"); out != "one\n" {
		t.Errorf("docker ps before=two: %q", out)
	}
	if out := d.dok("ps", "--filter", "expose=8080", "--format", "{{.Names}}"); out != "one\n" {
		t.Errorf("docker ps expose=8080: %q", out)
	}
}

// portOf is the host port runwhp port gives for a container's port.
func portOf(t *testing.T, name, port string) string {
	t.Helper()
	r := cli(t, "port", name, port)
	addr := strings.TrimSpace(strings.Split(r.stdout, "\n")[0])
	i := strings.LastIndex(addr, ":")
	if r.code != 0 || i < 0 {
		t.Fatalf("port %s %s: %+v", name, port, r)
	}
	return addr[i+1:]
}
