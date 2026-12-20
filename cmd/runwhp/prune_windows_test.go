//go:build windows

package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
)

// containerIn records a container in root with the given status and a
// writable layer of size bytes. A running one holds its lock until the
// test ends, as its runwhp would.
func containerIn(t *testing.T, root, name string, status container.Status, size int) *container.Container {
	t.Helper()
	s := container.Open(root)
	cfg := &container.Config{Version: container.ConfigVersion, ID: container.NewID(), Created: time.Now().UTC(), Args: []string{"true"}}
	c, err := s.Create(cfg, name)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(c.RW(), make([]byte, size), 0o644)
	l, err := s.Lock(c)
	if err != nil {
		t.Fatal(err)
	}
	l.WriteState(container.State{Status: status, Pid: os.Getpid()})
	if status == container.Running {
		t.Cleanup(func() { l.Close() })
	} else {
		l.Close()
	}
	return c
}

func TestContainerPrune(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUNWHP_ROOT", root)
	a := containerIn(t, root, "first", container.Stopped, 64<<10)
	b := containerIn(t, root, "second", container.Stopped, 128<<10)
	running := containerIn(t, root, "running", container.Running, 64<<10)

	prune := func(stdin string, args ...string) (string, int) {
		var out bytes.Buffer
		code := cmdContainer(append([]string{"prune"}, args...), strings.NewReader(stdin), &out)
		return out.String(), code
	}
	if out, code := prune("no\n"); code != 0 || out != "" {
		t.Errorf("declined: exit %d, %q", code, out)
	}
	out, code := prune("", "-f")
	if code != 0 || !strings.HasPrefix(out, "Deleted Containers:\n") || !strings.Contains(out, a.ID+"\n") || !strings.Contains(out, b.ID+"\n") ||
		strings.Contains(out, running.ID) || !strings.HasSuffix(out, "\nTotal reclaimed space: 192KiB\n") {
		t.Errorf("prune -f: exit %d\n%s", code, out)
	}
	cs, _ := container.Open(root).List()
	if len(cs) != 1 || cs[0].ID != running.ID {
		t.Errorf("left: %v", cs)
	}
	if out, _ := prune("y\n"); out != "Total reclaimed space: 0B\n" {
		t.Errorf("again: %q", out)
	}

	for _, args := range [][]string{{}, {"frobnicate"}, {"prune", "extra"}} {
		if code := cmdContainer(args, strings.NewReader(""), new(bytes.Buffer)); code != 2 {
			t.Errorf("container %q: exit %d, want 2", args, code)
		}
	}
	var ls bytes.Buffer
	// container ls is Docker's ps: short IDs.
	if code := cmdContainer([]string{"ls", "-q"}, nil, &ls); code != 0 || ls.String() != running.Short()+"\n" {
		t.Errorf("container ls -q: exit %d, %q", code, ls.String())
	}
}

// TestCLIPruneFilters prunes with Docker's filters through runwhp's CLI:
// what until and label pass, and what is refused before anything goes.
func TestCLIPruneFilters(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUNWHP_ROOT", root)
	made := func(name string, age time.Duration, labels map[string]string) *container.Container {
		cfg := &container.Config{Version: container.ConfigVersion, ID: container.NewID(), Created: time.Now().UTC().Add(-age), Args: []string{"true"}, Labels: labels}
		c, err := container.Open(root).Create(cfg, name)
		if err != nil {
			t.Fatal(err)
		}
		l, err := container.Open(root).Lock(c)
		if err != nil {
			t.Fatal(err)
		}
		l.WriteState(container.State{Status: container.Stopped})
		l.Close()
		return c
	}
	old := made("old", 2*time.Hour, map[string]string{"i54": "1"})
	young := made("young", 0, map[string]string{"i54": "1"})
	other := made("other", 2*time.Hour, nil)
	kept := made("kept", 2*time.Hour, map[string]string{"i54": "1", "keep": "yes"})

	run := func(f func([]string, io.Reader, io.Writer) int, args ...string) (string, int) {
		var out bytes.Buffer
		code := f(args, strings.NewReader(""), &out)
		return out.String(), code
	}
	for _, bad := range [][]string{
		{"prune", "-f", "--filter", "until=junk"},
		{"prune", "-f", "--filter", "before=x"},
		{"prune", "-f", "--filter", "label"},
	} {
		if out, code := run(cmdContainer, bad...); code != 1 || out != "" {
			t.Errorf("%q: exit %d, %q", bad, code, out)
		}
	}
	out, code := run(cmdContainer, "prune", "-f", "--filter", "label=i54", "--filter", "until=1h", "--filter", "label!=keep")
	if code != 0 || out != "Deleted Containers:\n"+old.ID+"\n\nTotal reclaimed space: 0B\n" {
		t.Errorf("container prune: exit %d\n%s", code, out)
	}
	cs, _ := container.Open(root).List()
	if len(cs) != 3 {
		t.Errorf("left %v, want young, other and kept (%s %s %s)", cs, young.Short(), other.Short(), kept.Short())
	}

	// Each kind refuses what Docker's daemon refuses for it; system prune
	// refuses until with --volumes, as Docker's CLI does.
	for _, c := range []struct {
		f    func([]string, io.Reader, io.Writer) int
		args []string
	}{
		{cmdImage, []string{"prune", "-f", "--filter", "until=junk"}},
		{cmdImage, []string{"prune", "-f", "-a", "--filter", "dangling=true"}},
		{cmdVolume, []string{"prune", "-f", "--filter", "until=1h"}},
		{cmdNetwork, []string{"prune", "-f", "--filter", "dangling=true"}},
		{cmdBuilder, []string{"prune", "-f", "--filter", "id=x"}},
		{cmdSystem, []string{"prune", "-f", "--volumes", "--filter", "until=1h"}},
		{cmdSystem, []string{"prune", "-f", "--filter", "bogus=1"}},
	} {
		if out, code := run(c.f, c.args...); code != 1 || out != "" {
			t.Errorf("%q: exit %d, %q", c.args, code, out)
		}
	}
	if cs, _ := container.Open(root).List(); len(cs) != 3 {
		t.Errorf("a refused prune removed containers: %v", cs)
	}
	if out, code := run(cmdBuilder, "prune", "-f", "--reserved-space", "lots"); code != 2 || out != "" {
		t.Errorf("--reserved-space lots: exit %d, %q", code, out)
	}
}

func TestBytesFlag(t *testing.T) {
	for v, want := range map[string]int64{"0": 0, "512": 512, "10GB": 10 << 30, "1.5k": 1536, "2MiB": 2 << 20} {
		var b bytesFlag
		if err := b.Set(v); err != nil || int64(b) != want {
			t.Errorf("%s: %d, %v; want %d", v, b, err, want)
		}
	}
	var b bytesFlag
	if b.Set("-1") == nil || b.Set("lots") == nil {
		t.Error("bad sizes taken")
	}
	if _, err := cliFilters([]string{"until"}); err == nil || err.Error() != "bad format of filter (expected name=value)" {
		t.Errorf("no =: %v", err)
	}
	if m, err := cliFilters([]string{"label=a=b", "label!=c", "until=1h"}); err != nil || len(m["label"]) != 1 || m["label"][0] != "a=b" || m["label!"][0] != "c" {
		t.Errorf("%v %v", m, err)
	}
}
