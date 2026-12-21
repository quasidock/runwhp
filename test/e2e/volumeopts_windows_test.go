//go:build windows

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/volume"
)

// bindVolume makes a volume backed by the host folder dir, with Docker's
// local driver's options, and o for its o option.
func bindVolume(t *testing.T, dir, o string) string {
	t.Helper()
	v := newVolume(t)
	if r := volumeCmd(t, nil, "", "create", "-o", "type=none", "-o", "o="+o, "-o", "device="+dir, v); r.code != 0 || r.stdout != v+"\n" {
		t.Fatalf("volume create: %+v", r)
	}
	return v
}

// TestVolumeBind: a volume backed by a host folder, as Docker's local
// driver makes one with type=none,o=bind,device=PATH: containers see the
// folder, at once and together; it is filled from the image while empty;
// inspect shows its options and folder; its removal leaves the folder.
func TestVolumeBind(t *testing.T) {
	parallel(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "host"), []byte("from-host\n"), 0o644)
	v := bindVolume(t, dir, "bind")

	expect(t, run(t, "-v", v+":/data", alpine, "sh", "-c", "cat /data/host; echo from-guest > /data/guest"), "from-host\n", 0)
	if data, err := os.ReadFile(filepath.Join(dir, "guest")); err != nil || string(data) != "from-guest\n" {
		t.Errorf("the folder: %q, %v", data, err)
	}

	// Two containers at once, the second while the first runs.
	a := newName(t)
	detached(t, "--name", a, "-v", v+":/data", alpine, "sleep", "60")
	expect(t, run(t, "-v", v+":/data", alpine, "sh", "-c", "echo second > /data/second"), "", 0)
	expect(t, execIn(t, a, "cat", "/data/second"), "second\n", 0)

	// inspect: Docker's options exactly as given, and the folder.
	var info []struct {
		Mountpoint string
		Options    map[string]string
	}
	if r := volumeCmd(t, nil, "", "inspect", v); json.Unmarshal([]byte(r.stdout), &info) != nil || len(info) != 1 ||
		info[0].Mountpoint != dir || !reflect.DeepEqual(info[0].Options, map[string]string{"type": "none", "o": "bind", "device": dir}) {
		t.Errorf("volume inspect: %+v", r)
	}
	if r := cli(t, "inspect", "-f", `{{range .Mounts}}{{.Type}} {{.Name}} {{.Source}}{{end}}`, a); r.stdout != "volume "+v+" "+dir+"\n" {
		t.Errorf("inspect's Mounts: %+v", r)
	}
	// system df leaves it out, as Docker's does.
	if r := cli(t, "system", "df", "-v"); strings.Contains(r.stdout, v) {
		t.Errorf("system df -v lists %s: %s", v, r.stdout)
	}
	cli(t, "delete", "-f", a)

	// Filled from the image while empty.
	empty := t.TempDir()
	filled := bindVolume(t, empty, "bind")
	expect(t, run(t, "-v", filled+":/etc/apk", alpine, "true"), "", 0)
	if _, err := os.Stat(filepath.Join(empty, "repositories")); err != nil {
		t.Errorf("the empty folder was not filled from the image: %v", err)
	}

	// Read-only, with o=bind,ro, and through --mount's volume-opt.
	ro := bindVolume(t, dir, "bind,ro")
	expect(t, run(t, "-v", ro+":/data", alpine, "sh", "-c", "cat /data/host; touch /data/x 2>&1"), "from-host\ntouch: /data/x: Read-only file system\n", 1)
	mounted := newVolume(t)
	expect(t, run(t, "--mount", "type=volume,src="+mounted+",dst=/data,volume-opt=type=none,volume-opt=o=bind,volume-opt=device="+dir, alpine, "cat", "/data/host"), "from-host\n", 0)

	// Removing the volume leaves the folder and its files.
	if r := volumeCmd(t, nil, "", "rm", v); r.code != 0 {
		t.Fatalf("volume rm: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "guest")); err != nil {
		t.Errorf("volume rm took the folder's files: %v", err)
	}

	// Docker's checks, in its words: at create, and of the folder at mount.
	if r := volumeCmd(t, nil, "", "create", "-o", "foo=1", newVolume(t)); r.code != 1 || !strings.Contains(r.stderr, `invalid option: "foo"`) {
		t.Errorf("volume create -o foo=1: %+v", r)
	}
	if r := volumeCmd(t, nil, "", "create", "-o", "o=bind", newVolume(t)); r.code != 1 || !strings.Contains(r.stderr, `missing required option: "type"`) {
		t.Errorf("volume create -o o=bind: %+v", r)
	}
	missing := bindVolume(t, filepath.Join(dir, "nosuch"), "bind")
	if r := run(t, "-v", missing+":/data", alpine, "true"); r.code == 0 || !strings.Contains(r.stderr, "failed to mount local volume") || !strings.Contains(r.stderr, "no such file or directory") {
		t.Errorf("a missing folder: %+v", r)
	}
}

// TestVolumeBindCompose: a project's volume with the local driver's
// driver_opts, through runwhp compose and Docker Compose: its containers
// use the host folder. Docker Compose passes a relative device as it is,
// so the project gives an absolute one.
func TestVolumeBindCompose(t *testing.T) {
	parallel(t)
	file := func(img, dir string) string {
		return `services:
  a:
    image: ` + img + `
    command: [sh, -c, "cat /data/host; echo from-compose > /data/compose"]
    volumes: [hostdata:/data]
volumes:
  hostdata:
    driver_opts: {type: none, o: bind, device: '` + dir + `'}
`
	}
	check := func(t *testing.T, dir string, r result) {
		t.Helper()
		if r.code != 0 || !strings.Contains(r.stdout, "from-host\n") {
			t.Errorf("compose run: %+v", r)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "compose")); err != nil || string(data) != "from-compose\n" {
			t.Errorf("the folder: %q, %v", data, err)
		}
	}
	folder := func(t *testing.T) string {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "host"), []byte("from-host\n"), 0o644)
		return dir
	}
	t.Run("runwhp", func(t *testing.T) {
		parallel(t)
		dir := folder(t)
		p := newComposeProject(t, newOwnStore(t).in(t), map[string]string{"compose.yaml": "name: e2ebind\n" + file(mirrored(t, alpine), dir)})
		check(t, dir, p.run("run", "--rm", "a"))
	})
	t.Run("docker", func(t *testing.T) {
		parallel(t)
		plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
		if plugin == "" {
			runwhp(t)
			t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
		}
		d := clientsAPI(t)
		installComposePlugin(t, d, plugin)
		dir := folder(t)
		proj := buildDir(t, map[string]string{"compose.yaml": file("alpine:3.20", dir)})
		compose := func(args ...string) result {
			t.Helper()
			return d.run(proj, nil, d.docker, append([]string{"compose", "-p", "e2ebind"}, args...)...)
		}
		t.Cleanup(func() { compose("down", "-v", "-t", "0") })
		check(t, dir, compose("run", "--rm", "a"))
		if r := d.docker1("volume", "inspect", "-f", "{{.Options.type}} {{.Options.device}}", "e2ebind_hostdata"); r.stdout != "none "+dir+"\n" {
			t.Errorf("volume inspect: %+v", r)
		}
	})
}

// TestVolumeTmpfs: a tmpfs volume, as Docker's local driver makes one with
// type=tmpfs,device=tmpfs: containers running at once share it, its o
// option sizes it and gives its directory's owner, and its files go once
// the last of them stops.
func TestVolumeTmpfs(t *testing.T) {
	parallel(t)
	v := newVolume(t)
	if r := volumeCmd(t, nil, "", "create", "-o", "type=tmpfs", "-o", "device=tmpfs", "-o", "o=size=10m,uid=1000", v); r.code != 0 {
		t.Fatalf("volume create: %+v", r)
	}
	a := newName(t)
	detached(t, "--name", a, "-v", v+":/t", alpine, "sh", "-c", "echo from-a > /t/a; exec sleep 60")
	waitFor(t, 15*time.Second, func() bool { return execIn(t, a, "test", "-s", "/t/a").code == 0 })
	expect(t, run(t, "-v", v+":/t", alpine, "sh", "-c", "stat -c '%a %u %g' /t; cat /t/a; echo from-b > /t/b"), "1777 1000 0\nfrom-a\n", 0)
	expect(t, execIn(t, a, "cat", "/t/b"), "from-b\n", 0)
	// Its size holds.
	if r := execIn(t, a, "sh", "-c", "dd if=/dev/zero of=/t/big bs=1M count=20 2>/dev/null; wc -c < /t/big"); r.code != 0 || strings.TrimSpace(r.stdout) == "20971520" {
		t.Errorf("a write past the size: %+v", r)
	}
	var info []struct{ Options map[string]string }
	if r := volumeCmd(t, nil, "", "inspect", v); json.Unmarshal([]byte(r.stdout), &info) != nil || len(info) != 1 ||
		!reflect.DeepEqual(info[0].Options, map[string]string{"type": "tmpfs", "device": "tmpfs", "o": "size=10m,uid=1000"}) {
		t.Errorf("volume inspect: %+v", r)
	}

	// Once the last container stops, its server does, and the files go.
	cli(t, "stop", "-t", "0", a)
	vol, err := volume.Open(storeDir(t)).Get(v)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool { _, err := vol.ServerStatus(); return err != nil })
	expect(t, run(t, "-v", v+":/t", alpine, "ls", "-A", "/t"), "", 0)

	// Docker's checks: of the options at create, and of o as it mounts.
	if r := volumeCmd(t, nil, "", "create", "-o", "type=tmpfs", newVolume(t)); r.code != 1 || !strings.Contains(r.stderr, `missing required option: "device"`) {
		t.Errorf("volume create -o type=tmpfs: %+v", r)
	}
	bad := newVolume(t)
	volumeCmd(t, nil, "", "create", "-o", "type=tmpfs", "-o", "device=tmpfs", "-o", "o=bogus=1", bad)
	if r := run(t, "-v", bad+":/t", alpine, "true"); r.code == 0 || !strings.Contains(r.stderr, "failed to mount local volume") || !strings.Contains(r.stderr, "invalid argument") {
		t.Errorf("o=bogus=1: %+v", r)
	}
}
