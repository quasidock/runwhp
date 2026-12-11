//go:build windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A container made with --network container:NAME runs in NAME's guest and
// shares its network, as Docker's shares NAME's network namespace.

// askLocal is a script that asks the server on localhost's port 5000,
// waiting for it to listen, and prints its answer.
const askLocal = `for i in $(seq 50); do r=$(nc -w 1 localhost 5000 </dev/null) && [ -n "$r" ] && { echo "$r"; exit 0; }; sleep 0.2; done; exit 1`

// netView prints what a container sees of its network.
const netView = `hostname; ip -4 -o addr show | awk '{print $2, $4}'; cat /etc/hosts /etc/resolv.conf`

func TestNetworkContainerShares(t *testing.T) {
	parallel(t)
	a := serving(t, "-m", "512m")
	expect(t, run(t, "--network", "container:"+a, alpine, "sh", "-c", askLocal), a+"\n", 0)
	// What it sees of the network is the other's, files included.
	want := execIn(t, a, "sh", "-c", netView)
	if want.code != 0 {
		t.Fatalf("in %s: %+v", a, want)
	}
	expect(t, run(t, "--network", "container:"+a, alpine, "sh", "-c", netView), want.stdout, 0)
	// A chain: one that shares the network of one that shares another's.
	b := newName(t)
	detached(t, "--name", b, "--network", "container:"+a, alpine, "sleep", "300")
	expect(t, run(t, "--network", "container:"+b, alpine, "sh", "-c", askLocal), a+"\n", 0)
}

func TestNetworkContainerLive(t *testing.T) {
	parallel(t)
	n1, n2 := newNetwork(t), newNetwork(t)
	a := serving(t, "--network", n1)
	b := newName(t)
	detached(t, "--name", b, "--network", "container:"+a, alpine, "sleep", "300")
	count := func() string {
		r := execIn(t, b, "sh", "-c", "ip -4 -o addr show | grep -cv ' lo '")
		return strings.TrimSpace(r.stdout)
	}
	if got := count(); got != "1" {
		t.Fatalf("interfaces before connect: %s", got)
	}
	if r := cli(t, "network", "connect", n2, a); r.code != 0 {
		t.Fatalf("network connect: %+v", r)
	}
	if got := count(); got != "2" {
		t.Errorf("interfaces after connect: %s", got)
	}
	ip := networksOf(t, a).Networks[n2].IPAddress
	if r := execIn(t, b, "cat", "/etc/hosts"); ip == "" || !strings.Contains(r.stdout, ip) {
		t.Errorf("hosts after connect has no %q: %+v", ip, r)
	}
	if r := cli(t, "network", "disconnect", n2, a); r.code != 0 {
		t.Fatalf("network disconnect: %+v", r)
	}
	if got := count(); got != "1" {
		t.Errorf("interfaces after disconnect: %s", got)
	}
}

func TestNetworkContainerCommands(t *testing.T) {
	parallel(t)
	a := serving(t, "-m", "512m")
	b := newName(t)
	detached(t, "--name", b, "-m", "256m", "--network", "container:"+a, alpine, "sh", "-c", "echo b-says-hi; exec sleep 300")
	waitLog(t, b, "b-says-hi")

	expect(t, execIn(t, b, "sh", "-c", askLocal), a+"\n", 0)
	// Each lists its own processes only.
	if r := cli(t, "top", a); r.code != 0 || strings.Contains(r.stdout, "sleep 300") || !strings.Contains(r.stdout, "nc -lk") {
		t.Errorf("top %s: %+v", a, r)
	}
	if r := cli(t, "top", b); r.code != 0 || !strings.Contains(r.stdout, "sleep 300") || strings.Contains(r.stdout, "nc -lk") {
		t.Errorf("top %s: %+v", b, r)
	}
	if r := cli(t, "stats", "--no-stream", b); r.code != 0 || !strings.Contains(r.stdout, "/ 256MiB") {
		t.Errorf("stats: %+v", r)
	}
	// cp both ways.
	dir := t.TempDir()
	src := filepath.Join(dir, "in.txt")
	os.WriteFile(src, []byte("copied in\n"), 0o644)
	if r := cli(t, "cp", src, b+":/tmp/in.txt"); r.code != 0 {
		t.Fatalf("cp in: %+v", r)
	}
	expect(t, execIn(t, b, "cat", "/tmp/in.txt"), "copied in\n", 0)
	if r := cli(t, "cp", b+":/tmp/in.txt", filepath.Join(dir, "out.txt")); r.code != 0 || readFile(t, filepath.Join(dir, "out.txt")) != "copied in\n" {
		t.Errorf("cp out: %+v", r)
	}
	// pause and unpause: B alone.
	if r := cli(t, "pause", b); r.code != 0 {
		t.Fatalf("pause: %+v", r)
	}
	if r := execIn(t, b, "true"); r.code == 0 || !strings.Contains(r.stderr, "is paused") {
		t.Errorf("exec in paused: %+v", r)
	}
	expect(t, execIn(t, a, "echo", "a-runs"), "a-runs\n", 0)
	if r := cli(t, "unpause", b); r.code != 0 {
		t.Fatalf("unpause: %+v", r)
	}
	expect(t, execIn(t, b, "echo", "thawed"), "thawed\n", 0)
	if r := cli(t, "update", "--cpus", "1", b); r.code != 0 {
		t.Errorf("update: %+v", r)
	}
	// Without -m, one shares its host's memory: its limit is the host's.
	c := newName(t)
	detached(t, "--name", c, "--network", "container:"+a, alpine, "sleep", "300")
	if s := stateOf(t, c); s.Memory != 0 {
		t.Errorf("memory without -m: %d", s.Memory)
	}
	if r := cli(t, "stats", "--no-stream", c); r.code != 0 || (!otherKernel() && !strings.Contains(r.stdout, "/ 512MiB")) {
		t.Errorf("stats without -m: %+v", r)
	}
	// What it records of its network.
	s := networksOf(t, b)
	if id := stateOf(t, a).ID; s.NetworkMode != "container:"+id || len(s.Networks) != 0 {
		t.Errorf("state's network: %+v, want container:%s and none", s, id)
	}
	// restart, kill and wait.
	if r := cli(t, "restart", "-t", "1", b); r.code != 0 {
		t.Fatalf("restart: %+v", r)
	}
	expect(t, execIn(t, b, "sh", "-c", askLocal), a+"\n", 0)
	if r := cli(t, "kill", b, "KILL"); r.code != 0 {
		t.Fatalf("kill: %+v", r)
	}
	expect(t, cli(t, "wait", b), "137\n", 0)
	// The next takes its place with a cgroup of its own, without its limit.
	expect(t, run(t, "--network", "container:"+a, alpine, "cat", "/sys/fs/cgroup/memory.max"), "max\n", 0)
	// The host runs on.
	expect(t, execIn(t, a, "echo", "still"), "still\n", 0)
}

func TestNetworkContainerStopsWithHost(t *testing.T) {
	parallel(t)
	a := serving(t)
	always, plain := newName(t), newName(t)
	detached(t, "--name", always, "--restart", "always", "--network", "container:"+a, alpine, "sleep", "300")
	detached(t, "--name", plain, "--network", "container:"+a, alpine, "sleep", "300")
	if r := cli(t, "stop", "-t", "1", a); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	if s := waitStatus(t, plain, "stopped", 15*time.Second); exitCodeOf(s) != 137 {
		t.Errorf("without a policy: %+v", s)
	}
	waitStatus(t, always, "restarting", 15*time.Second)
	if r := cli(t, "start", a); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	waitStatus(t, always, "running", 30*time.Second)
	expect(t, execIn(t, always, "sh", "-c", askLocal), a+"\n", 0)
	// Stopped as it waits for its host, it ends as it last ended.
	if r := cli(t, "stop", "-t", "1", a); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	waitStatus(t, always, "restarting", 15*time.Second)
	if r := cli(t, "stop", "-t", "1", always); r.code != 0 {
		t.Fatalf("stopping one that waits for its host: %+v", r)
	}
	if s := stateOf(t, always); s.Status != "stopped" || exitCodeOf(s) != 137 {
		t.Errorf("stopped as it waited: %+v", s)
	}
	for _, c := range []string{a, always} {
		if r := cli(t, "start", c); r.code != 0 {
			t.Fatalf("start %s: %+v", c, r)
		}
	}
	// Its host removed by force, it ends, as Docker's would start again.
	if r := cli(t, "delete", "-f", a); r.code != 0 {
		t.Fatalf("delete: %+v", r)
	}
	s := waitStatus(t, always, "stopped", 15*time.Second)
	if exitCodeOf(s) != 137 || !strings.Contains(s.Error, "joining network namespace of container: No such container: ") {
		t.Errorf("its host removed: exit code %d, %+v\nrunwhp.log:\n%s", exitCodeOf(s), s, diagLogAll(t, always))
	}
}

func TestNetworkContainerRefusals(t *testing.T) {
	parallel(t)
	a := newName(t)
	if r := cli(t, keepArgs("--name", a, alpine, "true")...); r.code != 0 {
		t.Fatalf("run: %+v", r)
	}
	r := run(t, "--network", "container:"+a, alpine, "true")
	if want := "cannot join network namespace of a non running container: container " + a + " is exited"; r.code != 125 || !strings.Contains(r.stderr, want) {
		t.Errorf("host stopped: %+v, want %q", r, want)
	}
	r = run(t, "--network", "container:e2e-missing-host", alpine, "true")
	if want := "joining network namespace of container: No such container: e2e-missing-host"; r.code != 125 || !strings.Contains(r.stderr, want) {
		t.Errorf("host missing: %+v, want %q", r, want)
	}
	// Created, it waits for its start.
	b := newName(t)
	created(t, "--name", b, "--network", "container:"+a, alpine, "true")
	if s := stateOf(t, b); s.Status != "created" {
		t.Errorf("created with its host stopped: %+v", s)
	}
	if r := cli(t, "start", b); r.code == 0 || !strings.Contains(r.stderr, "cannot join network namespace of a non running container") {
		t.Errorf("start with its host stopped: %+v", r)
	}
	// It stays created, with why, as Docker's does.
	if s := stateOf(t, b); s.Status != "created" || !strings.Contains(s.Error, "cannot join network namespace of a non running container") {
		t.Errorf("after its start failed: %+v", s)
	}
	n := newNetwork(t)
	if r := cli(t, "network", "connect", n, b); r.code == 0 || !strings.Contains(r.stderr, "container sharing network namespace with another container or host cannot be connected to any other network") {
		t.Errorf("network connect: %+v", r)
	}
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-p", "8080:80"}, "conflicting options: port publishing and the container type network mode"},
		{[]string{"--hostname", "h"}, "conflicting options: hostname and the network mode"},
		{[]string{"--dns", "1.1.1.1"}, "conflicting options: dns and the network mode"},
		{[]string{"--add-host", "h:1.2.3.4"}, "conflicting options: custom host-to-IP mapping and the network mode"},
	} {
		r := run(t, append(append([]string{"--network", "container:" + a}, c.flags...), alpine, "true")...)
		if r.code != 125 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%v: %+v, want %q", c.flags, r, c.want)
		}
	}
}

func TestNetworkContainerStorage(t *testing.T) {
	parallel(t)
	a := serving(t)
	v := newVolume(t)
	dir := t.TempDir()
	b := newName(t)
	detached(t, "--name", b, "--network", "container:"+a, "-v", v+":/data", "-v", dir+":/bind", "--tmpfs", "/scratch", "--read-only",
		alpine, "sh", "-c", "echo kept > /data/f; echo bound > /bind/f; echo t > /scratch/f && echo ready; exec sleep 300")
	waitLog(t, b, "ready")
	if r := execIn(t, b, "touch", "/etc/x"); r.code == 0 {
		t.Errorf("a read-only root took a write")
	}
	if got := readFile(t, filepath.Join(dir, "f")); got != "bound\n" {
		t.Errorf("bind mount: %q", got)
	}
	if r := cli(t, "stop", "-t", "1", b); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	if r := cli(t, "start", b); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	expect(t, execIn(t, b, "cat", "/data/f"), "kept\n", 0)
	if r := cli(t, "delete", "-f", b); r.code != 0 {
		t.Fatalf("delete: %+v", r)
	}
	// The volume is free for another, in a guest of its own.
	expect(t, run(t, "-v", v+":/data", alpine, "cat", "/data/f"), "kept\n", 0)
	// One run with --rm leaves nothing behind.
	r := run(t, "--network", "container:"+a, alpine, "sh", "-c", "echo x > /f; cat /f")
	expect(t, r, "x\n", 0)
}

func TestNetworkContainerMemory(t *testing.T) {
	parallel(t)
	ownKernel(t)
	a := serving(t, "-m", "512m")
	// A member fills more than its host's guest has to spare, which grows.
	r := run(t, "-m", "512m", "--network", "container:"+a, "--tmpfs", "/big:size=450m", alpine, "sh", "-c",
		"dd if=/dev/zero of=/big/f bs=1M count=400 2>/dev/null && echo filled")
	expect(t, r, "filled\n", 0)
	expect(t, execIn(t, a, "echo", "alive"), "alive\n", 0)
}

func TestNetworkContainerDaemon(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	img := mirrored(t, alpine)
	s.ok("pull", img)
	// The member is made first, so the daemon finds it before its host.
	s.ok("create", "--name", "host", "--restart", "always", img, "nc", "-lk", "-p", "5000", "-e", "echo", "host")
	s.ok("start", "host")
	s.ok("run", "-d", "--name", "member", "--restart", "always", "--network", "container:host", img, "sleep", "3600")
	s.ok("stop", "-t", "1", "member", "host")
	s.startDaemon()
	s.waitStatus("host", "running", 30*time.Second)
	s.waitStatus("member", "running", 30*time.Second)
	if r := s.cli("", "exec", "member", "sh", "-c", askLocal); r.code != 0 || r.stdout != "host\n" {
		t.Errorf("the member after the daemon started it: %+v", r)
	}
}
