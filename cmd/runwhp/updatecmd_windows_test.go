//go:build windows

package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	dcontainer "github.com/moby/moby/api/types/container"

	"github.com/quasidock/runwhp/internal/container"
)

func TestUpdateRestart(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUNWHP_ROOT", root)
	c := containerIn(t, root, "web", container.Stopped, 0)
	update := func(args ...string) (string, int) {
		var out bytes.Buffer
		code := cmdUpdate(args, &out)
		return out.String(), code
	}
	if out, code := update("--restart", "on-failure:3", "web"); code != 0 || out != "web\n" {
		t.Fatalf("update: %q, %d", out, code)
	}
	got, err := container.Open(root).Get(c.ID)
	if err != nil || got.Config.Restart != (container.RestartPolicy{Name: container.RestartOnFailure, MaxRetries: 3}) {
		t.Fatalf("recorded %+v, %v", got.Config.Restart, err)
	}
	// The rest of its configuration stays.
	if strings.Join(got.Config.Args, " ") != "true" {
		t.Errorf("args became %q", got.Config.Args)
	}
	if _, code := update("--restart=no", "web"); code != 0 {
		t.Fatal("update to no")
	}
	if got, _ := container.Open(root).Get(c.ID); got.Config.Restart.IsSet() {
		t.Errorf("still %v", got.Config.Restart)
	}
	if _, code := update("web"); code != 2 {
		t.Errorf("no flags: %d", code)
	}
	if _, code := update("--restart", "sometimes", "web"); code != 2 {
		t.Errorf("bad policy: %d", code)
	}
	if _, code := update("--restart", "always", "nosuch"); code != 1 {
		t.Errorf("no such container: %d", code)
	}

	rm := containerIn(t, root, "gone-soon", container.Stopped, 0)
	s := container.Open(root)
	l, err := s.Lock(rm)
	if err != nil {
		t.Fatal(err)
	}
	cfg := *rm.Config
	cfg.AutoRemove = true
	l.WriteConfig(&cfg)
	l.Close()
	rm, _ = s.Get(rm.ID)
	err = updateRestart(t.Context(), s, rm, container.RestartPolicy{Name: container.RestartAlways})
	if err == nil || !strings.Contains(err.Error(), "AutoRemove is enabled") {
		t.Errorf("--rm container: %v", err)
	}
	// Taking the policy away from one is no change at all.
	if err := updateRestart(t.Context(), s, rm, container.RestartPolicy{}); err != nil {
		t.Errorf("no to a --rm container: %v", err)
	}
}

func TestAPIRestartPolicy(t *testing.T) {
	for _, c := range []struct {
		in   dcontainer.RestartPolicy
		want string
		ok   bool
	}{
		{dcontainer.RestartPolicy{}, "no", true},
		{dcontainer.RestartPolicy{Name: "no"}, "no", true},
		{dcontainer.RestartPolicy{Name: "always"}, "always", true},
		{dcontainer.RestartPolicy{Name: "on-failure", MaximumRetryCount: 2}, "on-failure:2", true},
		{dcontainer.RestartPolicy{Name: "always", MaximumRetryCount: 2}, "", false},
		{dcontainer.RestartPolicy{Name: "sometimes"}, "", false},
	} {
		p, err := apiRestartPolicy(c.in)
		if (err == nil) != c.ok || c.ok && p.String() != c.want {
			t.Errorf("%+v: %v, %v", c.in, p, err)
		}
		if err != nil && httpStatus(err) != 400 {
			t.Errorf("%+v: status %d", c.in, httpStatus(err))
		}
	}
}

// TestUpdateResources changes a stopped container's resources, which needs
// no VM.
func TestUpdateResources(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RUNWHP_ROOT", root)
	c := containerIn(t, root, "web", container.Stopped, 0)
	if code := cmdUpdate([]string{"--cpus", "0.5", "--pids-limit", "20", "-m", "256m", "--restart", "always", "web"}, io.Discard); code != 0 {
		t.Fatalf("update: %d", code)
	}
	got, err := container.Open(root).Get(c.ID)
	if err != nil || got.Config.CPUs != 1 || got.Config.NanoCPUs != 5e8 || got.Config.PidsLimit != 20 || got.Config.Memory != 256<<20 || got.Config.Restart.Name != container.RestartAlways {
		t.Fatalf("recorded %+v, %v", got.Config, err)
	}
	// --cpuset-cpus of fewer CPUs than its vCPUs leaves it as many.
	if code := cmdUpdate([]string{"--cpuset-cpus", "0", "--cpuset-mems", "0", "web"}, io.Discard); code != 0 {
		t.Fatalf("update --cpuset-cpus: %d", code)
	}
	if got, err := container.Open(root).Get(c.ID); err != nil || got.Config.CPUs != 1 || got.Config.CpusetCpus != "0" || got.Config.CpusetMems != "0" {
		t.Fatalf("recorded %+v, %v", got.Config, err)
	}
	for _, args := range [][]string{{"--cpus", "1000"}, {"--cpus", "x"}, {"-m", "1k"}, {"--cpuset-cpus", "999"}, {"--cpuset-mems", "9"}} {
		if code := cmdUpdate(append(args, "web"), io.Discard); code != 2 {
			t.Errorf("%q: %d", args, code)
		}
	}
}

func TestAPIResources(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	for _, c := range []struct {
		in   dcontainer.Resources
		want container.Resources
		ok   bool
	}{
		{dcontainer.Resources{}, container.Resources{}, true},
		{dcontainer.Resources{NanoCPUs: 5e8, Memory: 256 << 20, PidsLimit: n(7)}, container.Resources{NanoCPUs: 5e8, Memory: 256 << 20, PidsLimit: 7}, true},
		{dcontainer.Resources{CPUQuota: 50000, PidsLimit: n(0)}, container.Resources{NanoCPUs: 5e8, PidsLimit: -1}, true},
		{dcontainer.Resources{PidsLimit: n(-1), CPUShares: 5, MemorySwap: -1}, container.Resources{PidsLimit: -1}, true},
		{dcontainer.Resources{CPUQuota: -1}, container.Resources{}, false},
		{dcontainer.Resources{CPUPeriod: 50000}, container.Resources{}, false},
		{dcontainer.Resources{CpusetCpus: "0", CpusetMems: "0"}, container.Resources{CpusetCpus: "0", CpusetMems: "0"}, true},
		{dcontainer.Resources{CpusetCpus: "0-999"}, container.Resources{}, false},
		{dcontainer.Resources{CpusetMems: "x"}, container.Resources{}, false},
		{dcontainer.Resources{Memory: 1}, container.Resources{}, false},
	} {
		got, _, err := apiResources(c.in)
		if (err == nil) != c.ok || c.ok && got != c.want {
			t.Errorf("%+v: %+v, %v; want %+v", c.in, got, err, c.want)
		}
		if err != nil && httpStatus(err) != 400 {
			t.Errorf("%+v: status %d", c.in, httpStatus(err))
		}
	}
}
