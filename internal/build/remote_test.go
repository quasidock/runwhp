package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
)

func TestRemoteURLs(t *testing.T) {
	for s, want := range map[string]string{
		"https://example.com/r.git":          "git",
		"https://example.com/r.git#main:sub": "git",
		"https://example.com/r.git?ref=main": "git",
		"git://example.com/r":                "git",
		"git@github.com:o/r.git":             "git",
		"ssh://git@example.com/r":            "git",
		"github.com/o/r":                     "git",
		"https://example.com/ctx.tar.gz":     "url",
		"http://example.com/Dockerfile":      "url",
		"https://example.com/r.gitx":         "url",
		`C:\work\dir`:                        "",
		"./dir":                              "",
	} {
		got := ""
		switch {
		case IsGitURL(s):
			got = "git"
		case IsURL(s):
			got = "url"
		}
		if got != want || IsRemote(s) != (want != "") {
			t.Errorf("%s: %q, want %q", s, got, want)
		}
	}
	for s, want := range map[string]gitRef{
		"https://h/r.git":        {remote: "https://h/r.git"},
		"https://h/r.git#v1:a/b": {remote: "https://h/r.git", ref: "v1", subdir: "a/b"},
		"https://h/r.git#:sub":   {remote: "https://h/r.git", subdir: "sub"},
		"https://h/r.git?ref=x&subdir=s/..//t&submodules=false&keep-git-dir=true": {remote: "https://h/r.git", ref: "x", subdir: "t", noSubmodules: true, keepGitDir: true},
		"https://h/r.git?ref=x#y":    {remote: "https://h/r.git", ref: "y"},
		"github.com/o/r#main":        {remote: "https://github.com/o/r", ref: "main"},
		"git@github.com:o/r.git#dev": {remote: "git@github.com:o/r.git", ref: "dev"},
	} {
		g, err := parseGitRef(s)
		if err != nil || g != want {
			t.Errorf("%s: %+v %v, want %+v", s, g, err, want)
		}
	}
	if _, err := parseGitRef("https://h/r.git?nope=1"); err == nil {
		t.Error("an unknown query key")
	}
}

// walked is what walking c's root gives, by name: type, mode, owner and
// link, as COPY takes them.
func walked(t *testing.T, c *Context) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := c.walk(context.Background(), "/", func(name string, hdr *tar.Header, open func() (io.ReadCloser, error)) error {
		s := fmt.Sprintf("%c %o %d:%d", hdr.Typeflag, hdr.Mode, hdr.Uid, hdr.Gid)
		if hdr.Linkname != "" {
			s += " -> " + hdr.Linkname
		}
		if open != nil {
			f, err := open()
			if err != nil {
				return err
			}
			b, _ := io.ReadAll(f)
			f.Close()
			s += " " + string(b)
		}
		out[name] = s
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// gitIn runs git in dir, as the test's own user, whatever the machine's
// configuration says of line ends and symlinks.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false",
		"-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// addBlob puts a file of mode in git's index, whatever the file system
// can hold: an executable, or a symlink, by its target.
func addBlob(t *testing.T, dir, mode, name, data string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "blob")
	os.WriteFile(f, []byte(data), 0o644)
	sum := gitIn(t, dir, "hash-object", "-w", f)
	gitIn(t, dir, "update-index", "--add", "--cacheinfo", mode+","+sum+","+name)
}

func TestFetchGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	// Submodules come from a path: the clone's git must allow it.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "protocol.file.allow")
	t.Setenv("GIT_CONFIG_VALUE_0", "always")

	mod := t.TempDir()
	gitIn(t, mod, "init", "-q")
	addBlob(t, mod, "100644", "m.txt", "module\n")
	gitIn(t, mod, "commit", "-q", "-m", "m")

	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	addBlob(t, repo, "100644", "Dockerfile", "FROM scratch\n")
	addBlob(t, repo, "100755", "sub/run.sh", "#!/bin/sh\necho lf\n")
	addBlob(t, repo, "120000", "sub/ln", "run.sh")
	addBlob(t, repo, "100644", "sub/Dockerfile", "FROM alpine\n")
	gitIn(t, repo, "commit", "-q", "-m", "one")
	gitIn(t, repo, "submodule", "add", "-q", filepath.ToSlash(mod), "sub/mod")
	gitIn(t, repo, "commit", "-q", "-m", "submodule")
	first := gitIn(t, repo, "rev-parse", "HEAD")
	gitIn(t, repo, "checkout", "-q", "-b", "other")
	addBlob(t, repo, "100644", "sub/other", "other\n")
	gitIn(t, repo, "commit", "-q", "-m", "other")
	gitIn(t, repo, "checkout", "-q", "main")

	src := filepath.ToSlash(repo)
	r := &Remote{Dir: t.TempDir()}
	if err := r.fetchGit(context.Background(), src+"#other:sub", false); err != nil {
		t.Fatal(err)
	}
	c, err := r.Context("")
	if err != nil {
		t.Fatal(err)
	}
	got := walked(t, c)
	for name, want := range map[string]string{
		"run.sh":    "0 755 0:0 #!/bin/sh\necho lf\n",
		"ln":        "2 777 0:0 -> run.sh",
		"other":     "0 644 0:0 other\n",
		"mod/m.txt": "0 644 0:0 module\n",
		"mod":       "5 755 0:0",
	} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q", name, got[name], want)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.Dir), ".git")); !os.IsNotExist(err) {
		t.Errorf(".git kept: %v", err)
	}
	clone := r.root
	r.Close()
	if _, err := os.Stat(clone); !os.IsNotExist(err) {
		t.Errorf("the clone is still there: %v", err)
	}

	// A commit, with .git kept; and the errors.
	r = &Remote{Dir: t.TempDir()}
	if err := r.fetchGit(context.Background(), src+"?ref="+first, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, ".git")); err != nil {
		t.Errorf(".git with keep-git-dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "sub", "other")); !os.IsNotExist(err) {
		t.Errorf("the commit's checkout has the other branch's file: %v", err)
	}
	r.Close()
	for ref, want := range map[string]string{
		"#nosuchref":      "repository does not contain ref nosuchref",
		"#main:nosuchdir": "invalid subdir nosuchdir",
	} {
		r = &Remote{Dir: t.TempDir()}
		if err := r.fetchGit(context.Background(), src+ref, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ref, err, want)
		}
	}
}

func TestFetchURL(t *testing.T) {
	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	tw.WriteHeader(&tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o750, Uid: 1000, Gid: 1000})
	tw.WriteHeader(&tar.Header{Name: "d/f", Typeflag: tar.TypeReg, Mode: 0o640, Uid: 1000, Gid: 1000, Size: 2})
	tw.Write([]byte("hi"))
	tw.WriteHeader(&tar.Header{Name: "ln", Typeflag: tar.TypeSymlink, Linkname: "d/f", Mode: 0o777})
	tw.WriteHeader(&tar.Header{Name: "Dockerfile", Typeflag: tar.TypeReg, Mode: 0o644, Size: 13})
	tw.Write([]byte("FROM scratch\n"))
	tw.Close()
	var gz, xzb bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(tarball.Bytes())
	zw.Close()
	xw, _ := xz.NewWriter(&xzb)
	xw.Write(tarball.Bytes())
	xw.Close()
	files := map[string][]byte{"/c.tar": tarball.Bytes(), "/c.tar.gz": gz.Bytes(), "/c.tar.xz": xzb.Bytes(), "/Dockerfile": []byte("FROM alpine\n")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	defer srv.Close()

	for _, p := range []string{"/c.tar", "/c.tar.gz", "/c.tar.xz"} {
		r, err := Fetch(context.Background(), srv.URL+p, FetchOptions{TempDir: t.TempDir()})
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		c, err := r.Context("")
		if err != nil {
			t.Fatal(err)
		}
		got := walked(t, c)
		if got["d"] != "5 750 1000:1000" || got["d/f"] != "0 640 1000:1000 hi" || got["ln"] != "2 777 0:0 -> d/f" || r.Dockerfile != nil {
			t.Errorf("%s: %q", p, got)
		}
		r.Close()
	}
	r, err := Fetch(context.Background(), srv.URL+"/Dockerfile", FetchOptions{TempDir: t.TempDir()})
	if err != nil || string(r.Dockerfile) != "FROM alpine\n" {
		t.Errorf("a Dockerfile URL: %v %q", err, r.Dockerfile)
	}
	r.Close()
	r, err = Fetch(context.Background(), srv.URL+"/c.tar.gz", FetchOptions{TempDir: t.TempDir(), Single: true})
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := r.Context(""); walked(t, c)["c.tar.gz"] == "" {
		t.Errorf("a named context's URL: %q", walked(t, c))
	}
	r.Close()
	if _, err := Fetch(context.Background(), srv.URL+"/nope.tar", FetchOptions{TempDir: t.TempDir()}); err == nil || err.Error() != "invalid response status 404" {
		t.Errorf("a 404: %v", err)
	}
}

// TestUpdateSubmodules has git's submodule update fail, and finds the
// URLs synced and the update tried again, once.
func TestUpdateSubmodules(t *testing.T) {
	for _, c := range []struct {
		name  string
		fails int // updates that fail before one succeeds
		want  string
		ok    bool
	}{
		{"at once", 0, "update --depth=1", true},
		{"deep", 1, "update --depth=1|update", true},
		{"after a sync", 2, "update --depth=1|update|sync|update --depth=1", true},
		{"never", 9, "update --depth=1|update|sync|update --depth=1|update", false},
	} {
		var calls []string
		fails := c.fails
		git := func(args ...string) ([]byte, error) {
			call := args[1]
			if slices.Contains(args, "--depth=1") {
				call += " --depth=1"
			}
			calls = append(calls, call)
			if call != "sync" && fails > 0 {
				fails--
				return nil, fmt.Errorf("git submodule: exit status 1")
			}
			return nil, nil
		}
		err := updateSubmodules(context.Background(), git)
		if got := strings.Join(calls, "|"); got != c.want || (err == nil) != c.ok {
			t.Errorf("%s: %s, %v", c.name, got, err)
		}
	}
}

func TestHeldConfig(t *testing.T) {
	for _, c := range []struct {
		stderr string
		held   bool
	}{
		{"error: could not write config file C:/x/.git/config: Permission denied\nfatal: could not set 'core.bare' to 'false'", true},
		{"error: could not lock config file .git/config: Permission denied", true},
		{"fatal: couldn't find remote ref nope", false},
		{"git@example.com: Permission denied (publickey).", false},
	} {
		if got := heldConfig(c.stderr); got != c.held {
			t.Errorf("heldConfig(%q) = %v", c.stderr, got)
		}
	}
}
