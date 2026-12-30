//go:build windows

package install

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/selfexe"
)

// TestMain has a copy of the test program say where it is, each time it is
// sent a line.
func TestMain(m *testing.M) {
	if os.Getenv("INSTALL_TEST_WHERE") == "" {
		os.Exit(m.Run())
	}
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		p, err := selfexe.File("beside")
		data, err2 := os.ReadFile(p)
		fmt.Println(p, err, string(data), err2)
	}
}

// where starts the copy of the test program at exe, and returns what asks it
// where it is, and what stops it.
func where(t *testing.T, exe string) (ask func() string) {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "INSTALL_TEST_WHERE=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); cmd.Wait() })
	r := bufio.NewReader(out)
	return func() string {
		io.WriteString(in, "\n")
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(line)
	}
}

// TestJunction starts a program through a junction and leads the junction to
// another version as it runs: it goes on finding its own version's files,
// even once it was moved aside, and the next one finds the other's.
func TestJunction(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "a folder, žluťoučký")
	var exe [2]string
	for i, v := range []string{"v1", "v2"} {
		at := filepath.Join(dir, "versions", v)
		if err := os.MkdirAll(at, 0o755); err != nil {
			t.Fatal(err)
		}
		exe[i] = filepath.Join(at, "prog.exe")
		if os.WriteFile(exe[i], data, 0o755) != nil || os.WriteFile(filepath.Join(at, "beside"), []byte(v), 0o644) != nil {
			t.Fatal("cannot make the versions")
		}
	}
	link := filepath.Join(dir, "current")
	want := func(ask func() string, v string) {
		t.Helper()
		if got, want := ask(), fmt.Sprint(filepath.Join(dir, "versions", v, "beside"), " <nil> ", v, " <nil>"); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	for i, v := range []string{"v1", "v2"} {
		if err := setJunction(link, filepath.Join(dir, "versions", v)); err != nil {
			t.Fatal(err)
		}
		if got, err := junctionTarget(link); err != nil || got != filepath.Join(dir, "versions", v) {
			t.Fatalf("the junction leads to %q (%v), want %s", got, err, v)
		}
		if i == 1 {
			break
		}
		first, late := where(t, filepath.Join(link, "prog.exe")), where(t, filepath.Join(link, "prog.exe"))
		want(first, "v1")
		defer func() {
			want(first, "v1")
			want(late, "v1") // which had not asked before
			want(where(t, filepath.Join(link, "prog.exe")), "v2")
		}()
		if err := os.Rename(exe[0], exe[0]+".old"); err != nil {
			t.Fatal(err)
		}
	}
	if err := setJunction(link, `\\server\share`); err == nil {
		t.Error("a junction to a network share was made")
	}
}
