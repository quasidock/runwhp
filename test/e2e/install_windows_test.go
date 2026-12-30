package e2e

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/quasidock/runwhp/internal/install"
	"github.com/quasidock/runwhp/internal/selfexe"
)

// releases are the releases of runwhp the tests make, by version.
var releases struct {
	sync.Mutex
	dirs map[string]*releaseDir
}

type releaseDir struct {
	once sync.Once
	dir  string
	err  error
}

// releaseOf is a folder with a release of runwhp called version, as its zip
// has it: runwhp.exe says that version, and the rest is what is beside the
// runwhp.exe the tests run. A version ending in -noinit has an init that
// cannot boot.
func releaseOf(t *testing.T, version string) string {
	t.Helper()
	from := filepath.Dir(selfexe.Real(runwhp(t)))
	releases.Lock()
	if releases.dirs == nil {
		releases.dirs = map[string]*releaseDir{}
	}
	r := releases.dirs[version]
	if r == nil {
		r = &releaseDir{}
		releases.dirs[version] = r
	}
	releases.Unlock()
	r.once.Do(func() { r.dir, r.err = makeRelease(from, version) })
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.dir
}

func makeRelease(from, version string) (string, error) {
	tmp, err := os.MkdirTemp("", "runwhp-release-")
	if err != nil {
		return "", err
	}
	helperDirs.add(tmp)
	dir := filepath.Join(tmp, "runwhp")
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go.exe"), "build", "-trimpath",
		"-ldflags", "-X main.runwhpVersion="+version, "-o", filepath.Join(dir, "runwhp.exe"), "github.com/quasidock/runwhp/cmd/runwhp")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building runwhp %s: %v\n%s", version, err, out)
	}
	files := map[string]string{"uninstall.ps1": filepath.Join("..", "..", "release", "uninstall.ps1"), "LICENSE": filepath.Join("..", "..", "LICENSE")}
	for _, name := range install.Programs[1:] {
		files[name] = filepath.Join(from, name)
	}
	for name, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if name == "runwhp-init" && strings.HasSuffix(version, "-noinit") {
			data = []byte("not an init")
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o755); err != nil {
			return "", err
		}
	}
	return dir, writeSums(dir)
}

// writeSums writes the SHA256SUMS of the files in dir.
func writeSums(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var sums strings.Builder
	for _, e := range entries {
		if e.Name() == install.SumsFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%x *%s\n", sha256.Sum256(data), e.Name())
	}
	return os.WriteFile(filepath.Join(dir, install.SumsFile), []byte(sums.String()), 0o644)
}

// installation is a runwhp installed for a test, with a registry key of its
// own in the place of the user's, a store and a docker configuration.
type installation struct {
	*ownStore
	install.Layout
	key, docker string
}

const userPath = `%USERPROFILE%\bin;C:\Tools;;`

func newInstallation(t *testing.T) *installation {
	t.Helper()
	s := newOwnStore(t)
	i := &installation{s, install.Layout{Root: filepath.Join(t.TempDir(), "Programs of Žofie", "runwhp")}, `Software\runwhp-e2e-` + rand.Text(), t.TempDir()}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, i.key+`\Environment`, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if err := k.SetExpandStringValue("Path", userPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		i.with(i.Program(), "", "docker-api", "stop")
		for _, sub := range []string{`\Uninstall\runwhp`, `\Uninstall`, `\Environment`, ``} {
			registry.DeleteKey(registry.CURRENT_USER, i.key+sub)
		}
	})
	return i
}

func (i *installation) env() []string {
	return append(environ(i.t), "RUNWHP_ROOT="+i.root, "RUNWHP_SETUP_KEY="+i.key, "DOCKER_CONFIG="+i.docker)
}

// with runs the program exe with args.
func (i *installation) with(exe, stdin string, args ...string) result {
	i.t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Env, cmd.Stdin = i.env(), strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := runGuarded(i.t, cmd)
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// setup installs the release in dir, and returns what it printed.
func (i *installation) setup(dir string, flags ...string) string {
	i.t.Helper()
	start := time.Now()
	r := i.with(filepath.Join(dir, "runwhp.exe"), "", append([]string{"setup", "--no-enable", "--dir", i.Root}, flags...)...)
	i.t.Logf("setup took %v:\n%s%s", time.Since(start).Round(time.Millisecond), r.stdout, r.stderr)
	if r.code != 0 {
		i.t.Fatalf("setup: exit %d", r.code)
	}
	return r.stdout
}

// now runs the runwhp installed, and fails the test unless it exits 0.
func (i *installation) now(args ...string) string {
	i.t.Helper()
	r := i.with(i.Program(), "", args...)
	if r.code != 0 {
		i.t.Fatalf("runwhp %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r.stdout
}

func (i *installation) path() string {
	i.t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, i.key+`\Environment`, registry.QUERY_VALUE)
	if err != nil {
		i.t.Fatal(err)
	}
	defer k.Close()
	v, kind, err := k.GetStringValue("Path")
	if err != nil || kind != registry.EXPAND_SZ {
		i.t.Fatalf("the user's PATH is %q, of kind %d (%v)", v, kind, err)
	}
	return v
}

// versionOf is the version of the runwhp that runs a container.
func (i *installation) versionOf(ref string) string {
	i.t.Helper()
	_, v, _ := install.Of(selfexe.ImagePath(i.state(ref).Pid))
	return v
}

func (i *installation) uninstall(stdin string, flags ...string) result {
	i.t.Helper()
	r := i.with("powershell.exe", stdin, append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", i.Uninstaller()}, flags...)...)
	i.t.Logf("uninstall.ps1 %s: exit %d\n%s%s", strings.Join(flags, " "), r.code, r.stdout, r.stderr)
	return r
}

// TestInstall installs a release in a folder with a space and other than
// ASCII letters, and again; a damaged one is refused, and a damaged
// installation mended.
func TestInstall(t *testing.T) {
	parallel(t)
	i := newInstallation(t)
	src := releaseOf(t, "1.0.1")
	i.setup(src)
	if want := userPath + i.Bin() + ";"; i.path() != want {
		t.Errorf("the user's PATH is %q, want %q", i.path(), want)
	}
	if out := i.now("version", "-f", "{{.Client.Version}}"); !strings.HasPrefix(out, "1.0.1") {
		t.Errorf("the runwhp installed is %s", out)
	}
	if out := i.now("check"); !strings.Contains(out, "as released") || strings.Contains(out, "PROBLEM") {
		t.Errorf("check:\n%s", out)
	}
	img := mirrored(t, alpine)
	if out := i.now(runArgs(img, "echo", "hello")...); out != "hello\n" {
		t.Errorf("a container of the runwhp installed says %q", out)
	}
	i.setup(src)
	if i.Installed() != "1.0.1" || i.path() != userPath+i.Bin()+";" {
		t.Errorf("installed again: version %s, PATH %q", i.Installed(), i.path())
	}

	// Its init is taken, as an antivirus would.
	if err := os.Remove(filepath.Join(i.Version("1.0.1"), "runwhp-init")); err != nil {
		t.Fatal(err)
	}
	r := i.with(i.Program(), "", "check")
	if r.code != 1 || !strings.Contains(r.stdout, "runwhp-init is missing") || !strings.Contains(r.stdout, "antivirus") {
		t.Errorf("check, with a file gone: exit %d\n%s", r.code, r.stdout)
	}
	i.setup(src)
	if out := i.now(runArgs(img, "echo", "mended")...); out != "mended\n" {
		t.Errorf("the mended runwhp's container says %q", out)
	}
	if left, _ := os.ReadDir(i.Versions()); len(left) != 1 {
		t.Errorf("%d versions are there, want one", len(left))
	}

	bad := t.TempDir()
	if err := os.CopyFS(bad, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(bad, "runwhp-buildkitd"), []byte("changed"), 0o755)
	if r := i.with(filepath.Join(bad, "runwhp.exe"), "", "setup", "--no-enable", "--dir", i.Root); r.code != 1 || !strings.Contains(r.stderr, "runwhp-buildkitd: not as it was released") {
		t.Errorf("a damaged release: exit %d\n%s", r.code, r.stderr)
	}
	// A build of one's own is no release.
	if r := i.with(runwhp(t), "", "setup", "--no-enable", "--dir", i.Root); r.code != 1 || !strings.Contains(r.stderr, "not a release") {
		if _, _, ok := install.Of(runwhp(t)); !ok {
			t.Errorf("a build of one's own: exit %d\n%s", r.code, r.stderr)
		}
	}
}

// TestInstallUpgrade upgrades runwhp as containers run. They go on, one that
// restarts by its policy with the files of its own version, though those of
// the version after could not boot it; the Engine API is the new one's; and
// the old version goes once nothing uses it.
func TestInstallUpgrade(t *testing.T) {
	parallel(t)
	i := newInstallation(t)
	i.setup(releaseOf(t, "1.0.1"))
	img := mirrored(t, alpine)
	i.now("pull", img)
	bg := func(name string, args ...string) {
		i.now(append([]string{"run", "-d", "--name", name}, withFlags(args)...)...)
	}
	bg("web", img, "sleep", "3600")
	bg("policy", "--restart", "always", img, "sh", "-c", "trap 'exit 1' TERM; sleep 3600 & wait")
	i.now("volume", "create", "--opt", "shared=true", "data")
	bg("one", "-v", "data:/data", img, "sleep", "3600")
	bg("two", "-v", "data:/data", img, "sleep", "3600")
	i.now("docker-api", "start")
	before := map[string]int{}
	names := []string{"web", "policy", "one", "two"}
	for _, n := range names {
		before[n] = i.state(n).Pid
	}
	same := func(when string) {
		t.Helper()
		for _, n := range names {
			if st := i.state(n); st.Pid != before[n] || st.Status != "running" {
				t.Errorf("%s: container %s is %s, of runwhp %d, want %d", when, n, st.Status, st.Pid, before[n])
			}
		}
	}

	out := i.setup(releaseOf(t, "1.0.2-noinit"))
	same("after an upgrade")
	if !strings.Contains(out, "4 containers (one, policy, two, web) go on running") || !strings.Contains(out, "in place of 1.0.1") {
		t.Errorf("setup said:\n%s", out)
	}
	if st := i.now("docker-api", "status"); !strings.Contains(st, "1.0.2-noinit") {
		t.Errorf("the Engine API is not the new version's:\n%s", st)
	}
	if r := i.with(i.Program(), "", runArgs(img, "true")...); r.code == 0 {
		t.Fatal("the version without an init ran a container: the test proves nothing")
	}
	// The container may end before the exec has said that it did.
	i.with(i.Program(), "", "exec", "policy", "kill", "1")
	for deadline := time.Now().Add(30 * time.Second); i.state("policy").RestartCount == 0 || i.state("policy").Status != "running"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("policy did not restart: %+v", i.state("policy"))
		}
	}
	if v := i.versionOf("policy"); v != "1.0.1" {
		t.Errorf("policy restarted as version %s", v)
	}

	i.setup(releaseOf(t, "1.0.3"))
	same("after another")
	if left, _ := os.ReadDir(i.Versions()); len(left) != 2 {
		t.Errorf("%d versions are there, want 1.0.1, which containers use, and 1.0.3", len(left))
	}
	// Containers of both versions share a volume.
	bg("three", "-v", "data:/data", img, "sleep", "3600")
	i.now("exec", "three", "sh", "-c", "echo new > /data/three")
	i.now("exec", "one", "sh", "-c", "echo old > /data/one")
	if got := i.now("exec", "two", "cat", "/data/three") + i.now("exec", "three", "cat", "/data/one"); got != "new\nold\n" {
		t.Errorf("across versions, the volume holds %q", got)
	}
	i.now("restart", "-t", "1", "web", "policy", "one", "two")
	for _, n := range append(names, "three") {
		if v := i.versionOf(n); v != "1.0.3" {
			t.Errorf("restarted, %s runs version %q", n, v)
		}
	}
	// The volume's server is still the old version's, for as long as it has
	// a client, and ends a moment after the last.
	i.now("stop", "-t", "1", "one", "two", "three")
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		i.setup(releaseOf(t, "1.0.3"))
		left, _ := os.ReadDir(i.Versions())
		if len(left) == 1 {
			break
		}
		if time.Now().After(deadline) {
			ps, _ := install.Running(i.Version("1.0.1"))
			t.Fatalf("version 1.0.1 stays: %v", ps)
		}
	}
}

// TestUninstall removes runwhp: not while containers run, unless told, and
// with nothing left but the store, or not even that.
func TestUninstall(t *testing.T) {
	parallel(t)
	i := newInstallation(t)
	src := releaseOf(t, "1.0.1")
	i.setup(src)
	img := mirrored(t, alpine)
	i.now(append([]string{"run", "-d", "--name", "web"}, withFlags([]string{img, "sleep", "3600"})...)...)
	i.now("docker-api", "start")

	gone := func(path string) bool { _, err := os.Lstat(path); return os.IsNotExist(err) }
	if r := i.uninstall(""); r.code != 3 || !strings.Contains(r.stderr, "web") {
		t.Errorf("with a container running: exit %d", r.code)
	}
	if st := i.state("web"); st.Status != "running" || gone(i.Bin()) {
		t.Fatalf("refused, it took something: the container is %s", st.Status)
	}
	if r := i.uninstall("", "-Stop"); r.code != 0 || !strings.Contains(r.stdout, i.root) {
		t.Errorf("told to stop it: exit %d", r.code)
	}
	if !gone(i.Root) {
		left, _ := os.ReadDir(i.Root)
		t.Errorf("%s is left, with %v", i.Root, left)
	}
	if i.path() != userPath {
		t.Errorf("the user's PATH is %q, want it as it was, %q", i.path(), userPath)
	}
	if k, err := registry.OpenKey(registry.CURRENT_USER, i.key+`\Uninstall\runwhp`, registry.QUERY_VALUE); err == nil {
		k.Close()
		t.Error("it is still among Installed apps")
	}
	if metas, _ := filepath.Glob(filepath.Join(i.docker, "contexts", "meta", "*")); len(metas) != 0 {
		t.Errorf("docker contexts are left: %v", metas)
	}
	if st := i.state("web"); st.Status != "stopped" {
		t.Errorf("the container is %s, want it stopped, and kept", st.Status)
	}

	// Installed again, the store is there; purged, it is not.
	i.setup(src)
	i.now("start", "web")
	if r := i.uninstall("n\n", "-Stop", "-Purge"); r.code != 0 || gone(i.root) {
		t.Errorf("a purge declined: exit %d, the store gone: %v", r.code, gone(i.root))
	}
	i.setup(src)
	if r := i.uninstall("y\n", "-Purge"); r.code != 0 || !gone(i.root) {
		t.Errorf("a purge: exit %d, the store gone: %v", r.code, gone(i.root))
	}
	if !gone(i.Root) || i.path() != userPath {
		t.Errorf("purged, runwhp is left in part; PATH is %q", i.path())
	}
}

// TestInstallScript runs install.ps1 against a server of the test's own:
// the latest release, one by its version, and ones that are not what their
// checksums say.
func TestInstallScript(t *testing.T) {
	parallel(t)
	i := newInstallation(t)
	www := t.TempDir()
	publish := func(at, version string) string {
		dir := filepath.Join(www, at)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		zip := filepath.Join(dir, "runwhp-windows-amd64.zip")
		// Windows's own tar writes zips.
		cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "tar.exe"), "-a", "-c", "-f", zip, "-C", filepath.Dir(releaseOf(t, version)), "runwhp")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tar: %v\n%s", err, out)
		}
		if err := writeSums(dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	publish(`latest\download`, "1.0.3")
	publish(`download\v1.0.1`, "1.0.1")
	bad := publish(`download\v6.6.6`, "1.0.1")
	f, err := os.OpenFile(filepath.Join(bad, "runwhp-windows-amd64.zip"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("x")
	f.Close()
	script, err := os.ReadFile(filepath.Join("..", "..", "release", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(www, "latest", "download", "install.ps1"), script, 0o644)
	srv := httptest.NewServer(http.FileServer(http.Dir(www)))
	defer srv.Close()
	ps := func(command string) result {
		t.Helper()
		start := time.Now()
		r := i.with("powershell.exe", "", "-NoProfile", "-Command", "$env:RUNWHP_RELEASES='"+srv.URL+"'; $u='"+srv.URL+"/latest/download/install.ps1'; "+command)
		t.Logf("%s: exit %d after %v\n%s%s", command, r.code, time.Since(start).Round(time.Millisecond), r.stdout, r.stderr)
		return r
	}
	with := "& ([scriptblock]::Create((irm $u))) -NoEnable -Dir '" + i.Root + "' "
	if r := ps(with + "-Version 1.0.1; $ErrorActionPreference; runwhp version -f '{{.Client.Version}}'"); r.code != 0 || !strings.Contains(r.stdout, "Continue\r\n1.0.1") {
		t.Errorf("a version: exit %d", r.code)
	}
	// An upgrade finds where it is.
	if r := ps("irm $u | iex"); r.code != 0 || i.Installed() != "1.0.3" {
		t.Errorf("the latest: exit %d, version %s", r.code, i.Installed())
	}
	if r := ps(with + "-Version v6.6.6"); r.code == 0 || !strings.Contains(r.stderr, "is not what") || i.Installed() != "1.0.3" {
		t.Errorf("a zip that is not what its checksum says: exit %d, version %s", r.code, i.Installed())
	}
	if r := ps(with + "-Version 7.7.7"); r.code == 0 || i.Installed() != "1.0.3" {
		t.Errorf("no such release: exit %d, version %s", r.code, i.Installed())
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "runwhp-install-*")); len(left) != 0 {
		t.Errorf("install.ps1 left %v", left)
	}
}

// tasksOf counts runwhp's scheduled tasks that start a program in dir. The
// Task Scheduler itself says, as schtasks prints a folder of Žofie's as one
// of Zofie's.
func tasksOf(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("powershell.exe", "-NoProfile", "-Command", `$ErrorActionPreference = 'Stop'
$s = New-Object -ComObject Schedule.Service
$s.Connect()
$n = 0
foreach ($f in $s.GetFolder('\').GetFolders(0)) {
	if ($f.Path -ne '\runwhp') { continue }
	foreach ($t in $f.GetTasks(1)) {
		foreach ($a in $t.Definition.Actions) { if ($a.Path.Trim('"').StartsWith($env:TASKS_OF, 'OrdinalIgnoreCase')) { $n++ } }
	}
}
$n`)
	cmd.Env = append(os.Environ(), "TASKS_OF="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("listing scheduled tasks: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestInstallDaemon upgrades runwhp as its daemon runs, from a scheduled
// task: the daemon and the Engine API it starts are then the new version's,
// from the same task, and go with the rest. It registers a real task, as
// TestDaemonEnable does, and runs as that does.
func TestInstallDaemon(t *testing.T) {
	mode := os.Getenv("RUNWHP_E2E_DAEMON_TASK")
	if mode == "" {
		t.Skip("registers a scheduled task: set RUNWHP_E2E_DAEMON_TASK=1, or s4u")
	}
	i := newInstallation(t)
	i.setup(releaseOf(t, "1.0.1"))
	t.Cleanup(func() { i.with(i.Program(), "", "daemon", "disable") })
	enable := []string{"daemon", "enable", "--docker-api"}
	if mode != "s4u" {
		enable = append(enable, "--logon-only")
	}
	i.now(enable...)
	img := mirrored(t, alpine)
	i.now("pull", img)
	i.now(append([]string{"run", "-d", "--name", "web"}, withFlags([]string{img, "sleep", "3600"})...)...)
	web := i.state("web").Pid
	if n := tasksOf(t, i.Root); n != "1" {
		t.Fatalf("%s tasks start a program of it, want 1", n)
	}
	start := time.Now()
	i.setup(releaseOf(t, "1.0.3"))
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the upgrade took %v, want 5 s at most", d)
	}
	if out := i.now("daemon", "status"); !strings.Contains(out, "1.0.3") {
		t.Errorf("the daemon is not the new version's:\n%s", out)
	}
	if out := i.now("docker-api", "status"); !strings.Contains(out, "1.0.3") {
		t.Errorf("the Engine API is not the new version's:\n%s", out)
	}
	if st := i.state("web"); st.Pid != web || st.Status != "running" {
		t.Errorf("the container is %s, of runwhp %d, want %d", st.Status, st.Pid, web)
	}
	if out := i.now("check"); strings.Contains(out, "PROBLEM") {
		t.Errorf("check:\n%s", out)
	}
	if r := i.uninstall("", "-Stop"); r.code != 0 {
		t.Errorf("uninstall: exit %d", r.code)
	}
	if n := tasksOf(t, i.Root); n != "0" {
		t.Errorf("%s tasks that start a program of it are left", n)
	}
	if _, err := os.Stat(i.Root); err == nil {
		t.Errorf("%s is left", i.Root)
	}
}

// TestNoHypervisor runs a build of runwhp that takes the Windows Hypervisor
// Platform to be off: every way to a container says so, soon, and downloads
// nothing.
func TestNoHypervisor(t *testing.T) {
	parallel(t)
	dir, root := t.TempDir(), t.TempDir()
	var wg sync.WaitGroup
	for name, tags := range map[string]string{"runwhp.exe": "", "runwhp-compose.exe": "compose"} {
		wg.Go(func() {
			cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go.exe"), "build", "-tags", tags,
				"-ldflags", "-X github.com/quasidock/runwhp/internal/hostcheck.pretend=1", "-o", filepath.Join(dir, name), "github.com/quasidock/runwhp/cmd/runwhp")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("building %s: %v\n%s", name, err, out)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM "+alpine+"\nRUN true\n"), 0o644)
	os.WriteFile(filepath.Join(src, "compose.yaml"), []byte("services:\n  a:\n    image: "+alpine+"\n  b:\n    build: .\n"), 0o644)
	cli := func(args ...string) (result, time.Duration) {
		cmd := exec.Command(filepath.Join(dir, "runwhp.exe"), args...)
		cmd.Dir, cmd.Env = src, append(environ(t), "RUNWHP_ROOT="+root)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		start := time.Now()
		err := runGuarded(t, cmd)
		return result{stdout.String(), stderr.String(), exitCode(err)}, time.Since(start)
	}
	cli("version") // an antivirus reads new programs as they first start
	cli("compose", "version")
	for _, c := range []struct {
		code int
		args []string
	}{
		{125, []string{"run", "--rm", alpine, "true"}},
		{125, []string{"run", "-d", alpine, "true"}},
		{125, []string{"create", alpine}},
		{1, []string{"build", "."}},
		{1, []string{"compose", "up", "-d"}},
		{1, []string{"compose", "build"}},
		{1, []string{"check"}},
	} {
		r, took := cli(c.args...)
		if out := r.stdout + r.stderr; r.code == 0 || !strings.Contains(out, "an optional feature of Windows that is off") || !strings.Contains(out, "runwhp check --enable") {
			t.Errorf("%v: exit %d\n%s", c.args, r.code, out)
		} else if r.code != c.code {
			t.Logf("%v: exit %d", c.args, r.code)
		}
		if took > 3*time.Second {
			t.Errorf("%v took %v", c.args, took)
		}
	}
	for _, sub := range []string{"images", "layers", "kernels"} {
		if left, _ := os.ReadDir(filepath.Join(root, sub)); len(left) != 0 {
			t.Errorf("%s holds %d entries: something was downloaded", sub, len(left))
		}
	}
}
