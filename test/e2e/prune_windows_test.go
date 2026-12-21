//go:build windows

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/quasidock/runwhp/internal/kernel"
	"github.com/quasidock/runwhp/internal/volume"
)

const busybox = "busybox:1.36"

// ownStore is a store of the test's own, so that removing images and
// pruning leave the user's alone. The kernels in the user's store are
// copied in, so that only images are fetched.
type ownStore struct {
	t    *testing.T
	root string
}

func newOwnStore(t *testing.T) *ownStore {
	t.Helper()
	runwhp(t)
	s := &ownStore{t, t.TempDir()}
	// Only the kernel runwhp boots: the user's store may hold those of earlier
	// builds, which a prune rightly removes.
	kernels, _ := filepath.Glob(filepath.Join(storeDir(t), "kernels", "sha256", strings.TrimPrefix(kernel.Default.Digest, "sha256:"), "bzImage"))
	for _, k := range kernels {
		rel, _ := filepath.Rel(storeDir(t), k)
		data, err := os.ReadFile(k)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(filepath.Join(s.root, rel)), 0o755)
		if err := os.WriteFile(filepath.Join(s.root, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Containers left running would hold the store's files, and so would
	// shared volumes' servers, until their grace ends.
	t.Cleanup(func() {
		for _, id := range strings.Fields(s.cli("", "list", "-q").stdout) {
			s.cli("", "delete", "-f", id)
		}
		stopVolumeServers(s.root)
	})
	return s
}

// stopVolumeServers stops the servers of a store's volumes, which serve no
// container once the test's are gone: a server a holder handed its
// sessions on to may still be starting, the volume marked served until it
// stops.
func stopVolumeServers(root string) {
	store := volume.Open(root)
	vs, _ := store.List()
	for _, v := range vs {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			cur, err := store.Get(v.Name)
			if err != nil {
				break
			}
			if _, err := cur.ServerStatus(); err != nil && !cur.Served {
				break
			}
			cur.StopIdleServer()
		}
	}
}

// in is the store as subtest t uses it: what fails there fails t.
func (s *ownStore) in(t *testing.T) *ownStore { return &ownStore{t, s.root} }

// cli runs runwhp on the store with exactly args, with stdin.
func (s *ownStore) cli(stdin string, args ...string) result {
	s.t.Helper()
	cmd := command(s.t, args...)
	cmd.Env = append(cmd.Env, "RUNWHP_ROOT="+s.root)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// ok runs runwhp on the store and fails the test unless it exits 0.
func (s *ownStore) ok(args ...string) result {
	s.t.Helper()
	r := s.cli("", args...)
	if r.code != 0 {
		s.t.Fatalf("runwhp %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r
}

// layers lists the layer files in the store.
func (s *ownStore) layers() []string {
	found, _ := filepath.Glob(filepath.Join(s.root, "layers", "sha256", "*.ext4"))
	for i, p := range found {
		found[i] = "sha256:" + strings.TrimSuffix(filepath.Base(p), ".ext4")
	}
	return found
}

// configDigest asks the registry for an image's configuration digest, which
// is its ID.
func configDigest(t *testing.T, ref string) string {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	img, err := remote.Image(r, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
	if err != nil {
		t.Fatal(err)
	}
	d, err := img.ConfigName()
	if err != nil {
		t.Fatal(err)
	}
	return d.String()
}

// mirror is a registry in this process that serves images first fetched
// from Docker Hub and kept under out\e2e-images. The tests of stores of
// their own pull every image they use into each store, and some pull over
// and over: from Docker Hub, which allows 100 anonymous pulls an hour, a
// few runs of the suite would use them up.
var mirror struct {
	once sync.Once
	host string
	mu   sync.Mutex
	refs map[string]*mirrorRef
}

// mirrorRef is one image's place in the mirror. Its lock is held while
// the image is fetched or pushed, so that a test wanting another image,
// as tests running at once do, does not wait behind a large one.
type mirrorRef struct {
	sync.Mutex
	pushed bool
}

func mirrorRefOf(ref string) *mirrorRef {
	mirror.mu.Lock()
	defer mirror.mu.Unlock()
	if mirror.refs == nil {
		mirror.refs = map[string]*mirrorRef{}
	}
	m := mirror.refs[ref]
	if m == nil {
		m = &mirrorRef{}
		mirror.refs[ref] = m
	}
	return m
}

// mirrored serves ref from the mirror and returns its reference there.
func mirrored(t *testing.T, ref string) string {
	t.Helper()
	mirror.once.Do(func() {
		srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
		mirror.host = strings.Replace(strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1", "localhost", 1)
	})
	m := mirrorRefOf(ref)
	m.Lock()
	defer m.Unlock()
	there := mirror.host + "/" + ref
	if m.pushed {
		return there
	}
	if err := remote.Write(parseRef(t, there), cachedImageLocked(t, ref)); err != nil {
		t.Fatal(err)
	}
	m.pushed = true
	return there
}

// cachedImage is ref's linux/amd64 image from out\e2e-images, which it is
// first fetched into, for tests that build images on others without asking
// Docker Hub each time.
func cachedImage(t *testing.T, ref string) v1.Image {
	t.Helper()
	m := mirrorRefOf(ref)
	m.Lock()
	defer m.Unlock()
	return cachedImageLocked(t, ref)
}

// cachedImageLocked is cachedImage, with ref's mirrorRef held.
func cachedImageLocked(t *testing.T, ref string) v1.Image {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "out", "e2e-images"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.NewReplacer("/", "_", ":", "_").Replace(ref)+".tar")
	if _, err := os.Stat(path); err != nil {
		img, err := remote.Image(parseRef(t, ref), remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}))
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(dir, 0o755)
		tmp := path + ".tmp"
		if err := tarball.WriteToFile(tmp, parseRef(t, ref), img); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	img, err := tarball.ImageFromPath(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// parseRef parses an image reference.
func parseRef(t *testing.T, ref string) name.Reference {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// repoOf is a reference without its tag.
func repoOf(ref string) string { return ref[:strings.LastIndex(ref, ":")] }

// TestImages lists and inspects pulled images.
func TestImages(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine, busybox := mirrored(t, alpine), mirrored(t, busybox)
	s.ok("pull", alpine)
	s.ok("pull", busybox)
	alpineID, busyboxID := configDigest(t, alpine), configDigest(t, busybox)

	// Docker 29's default view, then its older table.
	if r := s.ok("images"); !strings.HasPrefix(r.stdout, "IMAGE ") || !strings.Contains(r.stdout, alpine+" ") || !strings.Contains(r.stdout, busyboxID[7:19]) {
		t.Errorf("images:\n%s", r.stdout)
	}
	r := s.ok("images", "--format", "table")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "REPOSITORY") {
		t.Fatalf("images --format table:\n%s", r.stdout)
	}
	for _, want := range [][]string{{repoOf(alpine), "3.20", alpineID[7:19]}, {repoOf(busybox), "1.36", busyboxID[7:19]}} {
		found := false
		for _, l := range lines[1:] {
			f := strings.Fields(l)
			found = found || len(f) > 3 && f[0] == want[0] && f[1] == want[1] && f[2] == want[2]
		}
		if !found {
			t.Errorf("images lists no %v:\n%s", want, r.stdout)
		}
	}
	if r := s.ok("images", "-q"); strings.Count(r.stdout, "\n") != 2 {
		t.Errorf("images -q: %q", r.stdout)
	}
	if r := s.ok("image", "ls", "-q", repoOf(busybox)); r.stdout != busyboxID[7:19]+"\n" {
		t.Errorf("image ls -q busybox: %q", r.stdout)
	}

	// Docker's JSON lines.
	var rows []struct{ ID, Repository, Tag, Size string }
	for line := range strings.Lines(s.ok("images", "--format", "json").stdout) {
		var row struct{ ID, Repository, Tag, Size string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("images --format json: %v, %q", err, line)
		}
		rows = append(rows, row)
	}
	if len(rows) != 2 {
		t.Fatalf("images --format json: %+v", rows)
	}
	for _, row := range rows {
		if !strings.HasSuffix(row.Size, "MB") || row.ID != map[string]string{repoOf(alpine): alpineID, repoOf(busybox): busyboxID}[row.Repository][7:19] {
			t.Errorf("json row %+v", row)
		}
	}
	if out := s.ok("images", "--format", "{{.Repository}}:{{.Tag}} {{.Complete}}", "-f", "reference="+repoOf(alpine)).stdout; out != alpine+" true\n" {
		t.Errorf("images with a template: %q", out)
	}

	var infos []struct {
		Id       string
		RepoTags []string
		Os       string
		Config   struct{ Cmd []string }
	}
	if err := json.Unmarshal([]byte(s.ok("image", "inspect", busybox, alpineID[7:15]).stdout), &infos); err != nil || len(infos) != 2 {
		t.Fatalf("image inspect: %v", err)
	}
	if i := infos[0]; i.Id != busyboxID || len(i.RepoTags) != 1 || i.RepoTags[0] != busybox || i.Os != "linux" || len(i.Config.Cmd) == 0 {
		t.Errorf("inspect busybox: %+v", i)
	}
	if infos[1].Id != alpineID {
		t.Errorf("inspect by ID prefix: %+v", infos[1])
	}
}

// TestRmi removes images, an image a container was made from with -f, and
// that container's layers once it is gone.
func TestRmi(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine, busybox := mirrored(t, alpine), mirrored(t, busybox)
	s.ok("pull", alpine)
	s.ok("pull", busybox)
	before := len(s.layers())

	r := s.ok("rmi", busybox)
	if !strings.HasPrefix(r.stdout, "Untagged: "+busybox+"\nDeleted: sha256:") || len(s.layers()) != before-1 {
		t.Errorf("rmi %s: %q; %d layers, before %d", busybox, r.stdout, len(s.layers()), before)
	}
	if r := s.cli("", runArgs("--pull", "never", busybox, "true")...); r.code != 125 {
		t.Errorf("run of a removed image: exit %d, stderr %q", r.code, r.stderr)
	}
	if r := s.cli("", "rmi", busybox); r.code != 1 || !strings.Contains(r.stderr, "no such image") {
		t.Errorf("rmi again: exit %d, stderr %q", r.code, r.stderr)
	}

	s.ok(keepArgs("--name", "user", alpine, "echo", "hi")...)
	if r := s.cli("", "rmi", alpine); r.code != 1 || !strings.Contains(r.stderr, "used by container user") {
		t.Errorf("rmi of an image a container uses: exit %d, stderr %q", r.code, r.stderr)
	}
	// With -f, the record goes; the container keeps its layers, and starts.
	if r := s.ok("rmi", "-f", alpine); r.stdout != "Untagged: "+alpine+"\n" || len(s.layers()) != before-1 {
		t.Errorf("rmi -f: %q; %d layers", r.stdout, len(s.layers()))
	}
	if r := s.ok("start", "-a", "user"); r.stdout != "hi\n" {
		t.Errorf("start -a once its image is gone: %q", r.stdout)
	}
	if r := s.ok("image", "prune", "-f"); r.stdout != "Total reclaimed space: 0B\n" {
		t.Errorf("prune with the container there: %q", r.stdout)
	}
	s.ok("delete", "user")
	if r := s.ok("image", "prune", "-f"); !strings.HasPrefix(r.stdout, "Deleted Images:\ndeleted: sha256:") || len(s.layers()) != 0 {
		t.Errorf("prune once the container is gone: %q; layers %v", r.stdout, s.layers())
	}
}

// TestImagePrune removes the images no container uses, and keeps the one a
// running container uses.
func TestImagePrune(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine, busybox := mirrored(t, alpine), mirrored(t, busybox)
	s.ok("pull", alpine)
	s.ok("pull", busybox)
	id := strings.TrimSpace(s.ok(append([]string{"run", "-d"}, withFlags([]string{alpine, "sleep", "60"})...)...).stdout)

	if r := s.cli("n\n", "image", "prune", "-a"); r.code != 0 || r.stdout != "" || !strings.Contains(r.stderr, "Are you sure") {
		t.Errorf("prune declined: exit %d, %q, %q", r.code, r.stdout, r.stderr)
	}
	if r := s.ok("images", "-q"); strings.Count(r.stdout, "\n") != 2 {
		t.Errorf("images after declining: %q", r.stdout)
	}
	r := s.cli("y\n", "image", "prune", "-a")
	if r.code != 0 || !strings.Contains(r.stdout, "untagged: "+busybox+"\ndeleted: sha256:") || strings.Contains(r.stdout, alpine) {
		t.Errorf("prune -a: exit %d, %q", r.code, r.stdout)
	}
	if r := s.ok("images"); !strings.Contains(r.stdout, "alpine") || strings.Contains(r.stdout, "busybox") {
		t.Errorf("images after prune -a:\n%s", r.stdout)
	}
	if r := s.ok("exec", id, "echo", "alive"); r.stdout != "alive\n" {
		t.Errorf("the running container: %q", r.stdout)
	}
}

// TestPruneRace prunes over and over while an image is pulled and while
// containers are run: the lock keeps a prune from removing layers a pull
// has stored but not yet recorded, or that a run has resolved but not yet
// recorded its container with.
func TestPruneRace(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine, python := mirrored(t, alpine), mirrored(t, "python:3.12-slim")
	prune := func(stop chan struct{}, args ...string) *sync.WaitGroup {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if r := s.cli("", args...); r.code != 0 {
					t.Errorf("runwhp %s: exit %d, %s", strings.Join(args, " "), r.code, r.stderr)
				}
			}
		}()
		return &wg
	}

	// Layers nothing lists yet dangle, until the pull records its image.
	stop := make(chan struct{})
	wg := prune(stop, "image", "prune", "-f")
	r := s.cli("", "pull", python)
	close(stop)
	wg.Wait()
	if r.code != 0 {
		t.Fatalf("pull: exit %d, %s", r.code, r.stderr)
	}
	if r := s.cli("", runArgs("--pull", "never", python, "python3", "-c", "print(1)")...); r.code != 0 || r.stdout != "1\n" {
		t.Errorf("the pulled image: exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}

	// An image no container uses yet is unused, until the run records its
	// container.
	stop = make(chan struct{})
	wg = prune(stop, "image", "prune", "-a", "-f")
	var runs sync.WaitGroup
	for range 4 {
		runs.Add(1)
		go func() {
			defer runs.Done()
			for range 3 {
				if r := s.cli("", runArgs("--pull", "always", alpine, "true")...); r.code != 0 {
					t.Errorf("run: exit %d, %s", r.code, r.stderr)
				}
			}
		}()
	}
	runs.Wait()
	close(stop)
	wg.Wait()
}

// TestContainerPrune removes a stopped container and a created one, whose
// VM is stopped, and keeps a running one.
func TestContainerPrune(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine := mirrored(t, alpine)
	id := func(args ...string) string { return strings.TrimSpace(s.ok(args...).stdout) }
	s.ok(keepArgs("--name", "stopped", alpine, "true")...)
	stopped := id("list", "-q")
	created := id(append([]string{"create", "--name", "created"}, withFlags([]string{alpine, "sleep", "60"})...)...)
	running := id(append([]string{"run", "-d", "--name", "running"}, withFlags([]string{alpine, "sleep", "60"})...)...)
	var st struct{ Pid int }
	json.Unmarshal([]byte(s.ok("state", created).stdout), &st)
	if st.Pid == 0 {
		t.Fatal("the created container has no runwhp")
	}

	if r := s.cli("n\n", "container", "prune"); r.code != 0 || r.stdout != "" || len(strings.Fields(s.ok("list", "-q").stdout)) != 3 {
		t.Errorf("declined: exit %d, %q", r.code, r.stdout)
	}
	r := s.ok("container", "prune", "-f")
	if !strings.HasPrefix(r.stdout, "Deleted Containers:\n") || !strings.Contains(r.stdout, stopped+"\n") || !strings.Contains(r.stdout, created+"\n") ||
		strings.Contains(r.stdout, running) || strings.Contains(r.stdout, "Total reclaimed space: 0B") {
		t.Errorf("prune -f:\n%s", r.stdout)
	}
	if left := strings.Fields(s.ok("list", "-q").stdout); len(left) != 1 || left[0] != running {
		t.Errorf("left: %v", left)
	}
	if r := s.ok("exec", "running", "echo", "alive"); r.stdout != "alive\n" {
		t.Errorf("the running container: %q", r.stdout)
	}
	// The created container's runwhp is gone with it.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		out, _ := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", st.Pid), "/NH").Output()
		if !strings.Contains(string(out), "runwhp") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the created container's runwhp, %d, is still running", st.Pid)
		}
	}
}

// TestSystemDf counts a container's writable layer and its image.
func TestSystemDf(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine := mirrored(t, alpine)
	s.ok(keepArgs("--name", "big", alpine, "sh", "-c", "head -c 52428800 /dev/urandom > /big && sync")...)
	r := s.ok("system", "df")
	var containers []string
	for _, l := range strings.Split(r.stdout, "\n") {
		if strings.HasPrefix(l, "Containers") {
			containers = strings.Fields(l)
		}
	}
	if len(containers) < 5 || containers[1] != "1" || containers[2] != "0" || !strings.HasSuffix(containers[3], "MB") {
		t.Errorf("system df:\n%s", r.stdout)
	}
	if r := s.ok("system", "df", "-v"); !strings.Contains(r.stdout, "Containers space usage:") || !hasRow(r.stdout, repoOf(alpine), "3.20", "1") {
		t.Errorf("system df -v:\n%s", r.stdout)
	}
	var js struct {
		Containers []struct {
			Name string
			Size int64
		}
		Images []struct{ Containers int }
	}
	if err := json.Unmarshal([]byte(s.ok("system", "df", "-v", "--format", "json").stdout), &js); err != nil ||
		len(js.Containers) != 1 || js.Containers[0].Size < 50<<20 || len(js.Images) != 1 || js.Images[0].Containers != 1 {
		t.Errorf("system df --format json: %v, %+v", err, js)
	}
}

// hasRow reports whether a line of out starts with repo and tag and ends
// with last.
func hasRow(out, repo, tag, last string) bool {
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) > 3 && f[0] == repo && f[1] == tag && f[len(f)-1] == last {
			return true
		}
	}
	return false
}

// TestSystemPrune removes a stopped container, an image no container uses,
// an old kernel and an anonymous volume no container uses, and keeps a
// running container with its image and volume, and a volume that has a name.
func TestSystemPrune(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	alpine, busybox := mirrored(t, alpine), mirrored(t, busybox)
	old := filepath.Join(s.root, "kernels", "sha256", strings.Repeat("a", 64))
	os.MkdirAll(old, 0o755)
	os.WriteFile(filepath.Join(old, "bzImage"), make([]byte, 1<<20), 0o644)
	s.ok("volume", "create", "used")
	s.ok("volume", "create", "free")
	anon := strings.TrimSpace(s.ok("volume", "create").stdout)
	running := strings.TrimSpace(s.ok(append([]string{"run", "-d", "-v", "used:/data"}, withFlags([]string{alpine, "sleep", "60"})...)...).stdout)
	s.ok(keepArgs("--name", "stopped", busybox, "true")...)

	r := s.cli("", "system", "prune")
	if r.code != 0 || r.stdout != "" || !strings.Contains(r.stderr, "all dangling images") || strings.Contains(r.stderr, "volumes") {
		t.Errorf("declined: exit %d, %q, %q", r.code, r.stdout, r.stderr)
	}
	r = s.ok("system", "prune", "-a", "--volumes", "-f")
	for _, want := range []string{"Deleted Containers:\n", "untagged: " + busybox + "\ndeleted: sha256:", "Deleted Kernels:\nsha256:" + strings.Repeat("a", 64) + "\n", "Deleted Volumes:\n" + anon + "\n\n", "Total reclaimed space: "} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("system prune lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, alpine) || strings.Contains(r.stdout, running) {
		t.Errorf("system prune removed what the running container uses:\n%s", r.stdout)
	}
	if left := strings.Fields(s.ok("list", "-q").stdout); len(left) != 1 || left[0] != running {
		t.Errorf("containers left: %v", left)
	}
	if r := s.ok("images"); !strings.Contains(r.stdout, "alpine") || strings.Contains(r.stdout, "busybox") {
		t.Errorf("images left:\n%s", r.stdout)
	}
	if r := s.ok("volume", "ls", "-q"); r.stdout != "free\nused\n" {
		t.Errorf("volumes left: %q", r.stdout)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old kernel: %v", err)
	}

	// What went is pulled again when it is needed.
	s.ok("delete", "-f", running)
	expect(t, s.ok(runArgs(busybox, "echo", "back")...), "back\n", 0)
}
