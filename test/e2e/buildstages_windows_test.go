package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// cliEnv runs runwhp on the store with args and env added.
func (s *ownStore) cliEnv(env []string, args ...string) result {
	s.t.Helper()
	cmd := command(s.t, args...)
	cmd.Env = append(append(cmd.Env, "RUNWHP_ROOT="+s.root), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// layerListing lists each layer of image, as save writes it: every entry's
// name, type, mode, owner, size, link and content, but not its times, which
// a build of the same Dockerfile a second later changes.
func layerListing(t *testing.T, s *ownStore, image string) []string {
	t.Helper()
	r := s.ok("save", image)
	files := map[string][]byte{}
	tr := tar.NewReader(strings.NewReader(r.stdout))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		files[hdr.Name] = data
	}
	var manifest []struct{ Layers []string }
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil || len(manifest) != 1 {
		t.Fatalf("manifest.json: %v", err)
	}
	var out []string
	for _, l := range manifest[0].Layers {
		var b strings.Builder
		lr := tar.NewReader(bytes.NewReader(files[l]))
		for {
			hdr, err := lr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("layer %s: %v", l, err)
			}
			h := sha256.New()
			io.Copy(h, lr)
			fmt.Fprintf(&b, "%s %c %o %d:%d %d %s %s %v\n", hdr.Name, hdr.Typeflag, hdr.Mode, hdr.Uid, hdr.Gid, hdr.Size, hdr.Linkname, hex.EncodeToString(h.Sum(nil))[:12], hdr.PAXRecords)
		}
		out = append(out, b.String())
	}
	return out
}

// TestBuildParallelStages builds independent stages at once, each in a
// worker process of its own, and copies from them while their roots are
// served live: COPY --from keeps hard links and owners, and the layers are
// those of a build one stage at a time.
func TestBuildParallelStages(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base := mirrored(t, alpine)
	dir := buildDir(t, map[string]string{"Dockerfile": fmt.Sprintf(`FROM %[1]s AS a
RUN echo ready a; sleep 2; mkdir -p /out/a && echo a > /out/a/f && ln /out/a/f /out/a/hl && chown -R 7:8 /out
FROM %[1]s AS b
RUN echo ready b; sleep 2; mkdir -p /out/b && echo b > /out/b/f && chmod 600 /out/b/f
FROM b AS c
RUN rm /out/b/f && echo c > /out/c
FROM %[1]s
COPY --from=a /out /app
COPY --from=c /out /app
RUN rm /app/a/hl
`, base)})
	r := s.ok("build", "--no-cache", "-t", "par:1", dir)
	// a's RUN and b's start before either is done.
	if !overlapped(t, r.stderr) {
		t.Errorf("stages a and b's RUNs did not run at once:\n%s", r.stderr)
	}
	if got := s.ok("run", "--rm", "par:1", "sh", "-c", "cat /app/a/f /app/c; stat -c '%u:%g %a' /app/a/f /app/b; ls /app/b | wc -l; ls /app/a").stdout; got != "a\nc\n7:8 644\n0:0 755\n0\nf\n" {
		t.Errorf("the image's files: %q", got)
	}
	serial := s.cliEnv([]string{"RUNWHP_BUILD_WORKERS=1"}, "build", "--no-cache", "-t", "par:serial", dir)
	if serial.code != 0 {
		t.Fatalf("one stage at a time: %d\n%s", serial.code, serial.stderr)
	}
	if overlapped(t, serial.stderr) {
		t.Errorf("RUNWHP_BUILD_WORKERS=1 built stages at once:\n%s", serial.stderr)
	}
	at, one := layerListing(t, s, "par:1"), layerListing(t, s, "par:serial")
	if len(at) != len(one) {
		t.Fatalf("%d layers built at once, %d one stage at a time", len(at), len(one))
	}
	for i := range at {
		if at[i] != one[i] {
			t.Errorf("layer %d built at once:\n%s\none stage at a time:\n%s", i, at[i], one[i])
		}
	}
}

// overlapped reports whether stage a's RUN and stage b's each started before
// the other was done, in a build's progress.
func overlapped(t *testing.T, progress string) bool {
	t.Helper()
	vertex := map[string]string{}
	for _, name := range []string{"a", "b"} {
		m := regexp.MustCompile(`#(\d+) \[` + name + ` 2/2\] RUN`).FindStringSubmatch(progress)
		if m == nil {
			t.Fatalf("no RUN of stage %s:\n%s", name, progress)
		}
		vertex[name] = m[1]
	}
	for _, x := range [][2]string{{"a", "b"}, {"b", "a"}} {
		started := strings.Index(progress, "#"+vertex[x[0]]+" [")
		done := strings.Index(progress, "#"+vertex[x[1]]+" DONE")
		if started < 0 || done < 0 || started > done {
			return false
		}
	}
	return true
}

// TestBuildInterruptStages stops a build while two stages run, in two
// processes: the build exits 130, and leaves no worker running and no step
// disk behind.
func TestBuildInterruptStages(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base := mirrored(t, alpine)
	dir := buildDir(t, map[string]string{"Dockerfile": fmt.Sprintf(`FROM %[1]s AS a
RUN echo ready a; sleep 300
FROM %[1]s AS b
RUN echo ready b; sleep 300
FROM %[1]s
COPY --from=a /etc/hostname /a
COPY --from=b /etc/hostname /b
`, base)})
	cmd := command(t, "build", dir)
	cmd.Env = append(cmd.Env, "RUNWHP_ROOT="+s.root)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(stderr.String(), " ready a\n") || !strings.Contains(stderr.String(), " ready b\n"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			t.Fatalf("both RUNs never got ready:\n%s", stderr.String())
		}
	}
	if n := workersOf(t, s.root); n != 1 {
		t.Errorf("%d build workers run for two stages, want 1 beside the build", n)
	}
	const ctrlBreak = 1
	if r, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent").Call(ctrlBreak, uintptr(cmd.Process.Pid)); r == 0 {
		cmd.Process.Kill()
		t.Skipf("cannot send Ctrl+Break here (no shared console?): %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if code := exitCode(err); code != 130 {
			t.Errorf("exit %d after Ctrl+C:\n%s", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the build did not stop after Ctrl+C")
	}
	for deadline := time.Now().Add(10 * time.Second); workersOf(t, s.root) != 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a build worker outlived the build")
		}
	}
	if disks, _ := filepath.Glob(filepath.Join(s.root, "scratch", "*")); len(disks) != 0 {
		t.Errorf("step disks left: %q", disks)
	}
}

// workersOf counts the build workers on the store at root.
func workersOf(t *testing.T, root string) int {
	t.Helper()
	cmd := exec.Command("powershell", "-NoProfile", "-Command",
		`@(Get-CimInstance Win32_Process -Filter "Name='runwhp.exe'" | Where-Object { $_.CommandLine -like '*__build-worker*' -and $_.CommandLine.Contains($env:WORKER_ROOT) }).Count`)
	cmd.Env = append(os.Environ(), "WORKER_ROOT="+root)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("listing processes: %v", err)
	}
	var n int
	fmt.Sscan(strings.TrimSpace(string(out)), &n)
	return n
}
