//go:build linux || freebsd

package guestproc

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// container makes a root with the files and links given, by path: a link's
// value starts with "->", and a program's with "#!".
func container(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, v := range files {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch {
		case len(v) > 2 && v[:2] == "->":
			err = os.Symlink(v[2:], p)
		case len(v) > 2 && v[:2] == "#!":
			err = os.WriteFile(p, []byte(v), 0o755)
		default:
			err = os.WriteFile(p, []byte(v), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestResolve(t *testing.T) {
	root := container(t, map[string]string{
		"usr/bin/sh": "#!x", "bin": "->usr/bin", "abs": "->/usr/bin/sh", "up": "->../../../usr/bin", "usr/deep": "->../../../../etc",
		"etc/passwd": "root", "loop": "->loop", "gone": "->/no/such",
	})
	for p, want := range map[string]string{
		"/": "", "usr/bin/sh": "usr/bin/sh", "/bin/sh": "usr/bin/sh", "/abs": "usr/bin/sh", "/up/sh": "usr/bin/sh",
		"/usr/deep/passwd": "etc/passwd", "/etc/../../../bin/./sh": "usr/bin/sh", "/etc/new": "etc/new",
	} {
		got, err := Resolve(root, p)
		if err != nil || got != filepath.Join(root, want) {
			t.Errorf("Resolve(%s) = %s, %v; want %s below the root", p, got, err, want)
		}
	}
	for p, want := range map[string]error{"/loop": syscall.ELOOP, "/no/such/dir": syscall.ENOENT, "/gone": syscall.ENOENT, "/etc/passwd/x": syscall.ENOTDIR} {
		if got, err := Resolve(root, p); !errors.Is(err, want) {
			t.Errorf("Resolve(%s) = %s, %v; want %v", p, got, err, want)
		}
	}
	if got, err := Resolve("/", "a/../b"); got != "/b" || err != nil {
		t.Errorf("Resolve at / = %s, %v", got, err)
	}
}

func TestLookPath(t *testing.T) {
	root := container(t, map[string]string{
		"usr/bin/tool": "#!x", "bin": "->usr/bin", "usr/local/bin/linked": "->/usr/bin/tool", "opt/data": "plain", "opt/dir/x": "", "work/run": "#!x",
	})
	const env = "/usr/local/bin:/opt:/bin"
	for _, c := range []struct {
		name, want string
		code       int
	}{
		{"tool", "/bin/tool", 0}, {"linked", "/usr/local/bin/linked", 0}, {"./run", "/work/run", 0}, {"/usr/bin/tool", "/usr/bin/tool", 0},
		{"data", "", guestspec.ExitCannotInvoke}, {"dir", "", guestspec.ExitCannotInvoke}, {"/opt/data", "", guestspec.ExitCannotInvoke},
		{"none", "", guestspec.ExitNotFound}, {"/none", "", guestspec.ExitNotFound},
	} {
		got, err := LookPath(root, c.name, "/work", env)
		if got != c.want || c.code != 0 && AsFailure(err).Code != c.code || c.code == 0 && err != nil {
			t.Errorf("LookPath(%s) = %q, %v; want %q, code %d", c.name, got, err, c.want, c.code)
		}
	}
}

func TestResolveUser(t *testing.T) {
	root := container(t, map[string]string{
		"etc/passwd": "->/conf/passwd", "conf/passwd": "root:x:0:0:r:/root:/bin/sh\nwww:x:80:81:w:/web:/bin/sh\n", "etc/group": "wheel:*:0:root\nmail:*:6:\n",
	})
	u, err := ResolveUser(root, &guestspec.Spec{User: "www", GroupAdd: []string{"mail"}})
	if err != nil || u.UID != 80 || u.GID != 81 || u.Home != "/web" || len(u.Groups) != 1 || u.Groups[0] != 6 {
		t.Errorf("www is %+v, %v", u, err)
	}
	if _, err := ResolveUser(root, &guestspec.Spec{User: "nobody-here"}); AsFailure(err).Code != guestspec.ExitRuntime || err == nil {
		t.Errorf("a user not there: %v", err)
	}
}

func TestEnv(t *testing.T) {
	env := Env([]string{"A=1", "PATH="}, "h", passwd.User{Home: "/web"}, true)
	for k, want := range map[string]string{"A": "1", "PATH": defaultPath, "HOSTNAME": "h", "HOME": "/web", "TERM": "xterm", "B": ""} {
		if got := LookupEnv(env, k); got != want {
			t.Errorf("%s is %q, not %q", k, got, want)
		}
	}
}
