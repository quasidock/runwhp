//go:build linux || freebsd

// Package guestproc is what the inits of a Linux guest and of a FreeBSD one
// have in common in running a container's processes: their standard streams
// and terminals, the commands and users the container's files name, the
// children init reaps, and the server runwhp exec talks to.
//
// Each init gives it what is its system's own: how a terminal is made, how
// a process starts in the container, and what its signals are called.
package guestproc

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// Logf takes what went wrong, and Debugf what is worth knowing with --debug.
// An init sets both before anything else.
var (
	Logf   = func(format string, a ...any) {}
	Debugf = func(format string, a ...any) {}
)

const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// Failure is an error with the exit code the host should report.
type Failure struct {
	Code int
	Err  error
}

func (f *Failure) Error() string { return f.Err.Error() }

// Fail is a Failure with code and a message made as fmt.Errorf makes one.
func Fail(code int, format string, a ...any) *Failure {
	return &Failure{code, fmt.Errorf(format, a...)}
}

// AsFailure is err as a Failure, a failure of runwhp's own unless it is one.
func AsFailure(err error) *Failure {
	var f *Failure
	if errors.As(err, &f) {
		return f
	}
	return &Failure{guestspec.ExitRuntime, err}
}

// readIn reads a file of the container whose root is root, or nothing.
func readIn(root, p string) []byte {
	host, err := Resolve(root, p)
	if err != nil {
		return nil
	}
	data, _ := os.ReadFile(host)
	return data
}

// LookupUser resolves a user, as Spec.User names one, against /etc/passwd
// and /etc/group of the container whose root is root.
func LookupUser(root, who string) (passwd.User, error) {
	return passwd.Resolve(who, readIn(root, "etc/passwd"), readIn(root, "etc/group"))
}

// ResolveUser resolves the container's user, with the groups --group-add
// gives it.
func ResolveUser(root string, spec *guestspec.Spec) (passwd.User, error) {
	user, err := LookupUser(root, spec.User)
	if err == nil && len(spec.GroupAdd) > 0 {
		err = user.AddGroups(spec.GroupAdd, readIn(root, "etc/group"))
	}
	if err != nil {
		return user, Fail(guestspec.ExitRuntime, "%v", err)
	}
	return user, nil
}

// Env is a process's environment: env, with PATH, HOSTNAME, HOME
// and, with a terminal, TERM set where env does not set them.
func Env(env []string, hostname string, user passwd.User, tty bool) []string {
	env = append([]string(nil), env...)
	if LookupEnv(env, "PATH") == "" {
		env = append(env, "PATH="+defaultPath)
	}
	if LookupEnv(env, "HOSTNAME") == "" && hostname != "" {
		env = append(env, "HOSTNAME="+hostname)
	}
	if LookupEnv(env, "HOME") == "" {
		env = append(env, "HOME="+user.Home)
	}
	if tty && LookupEnv(env, "TERM") == "" {
		env = append(env, "TERM=xterm")
	}
	return env
}

// LookupEnv is the value of key in env, or empty.
func LookupEnv(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
			return v
		}
	}
	return ""
}

// LookPath finds the command the way a shell inside the container, whose
// root is root, would, returning its path inside the container.
// exec.LookPath cannot be used: it would search init's PATH from init's
// working directory, not the container's.
func LookPath(root, name, cwd, pathEnv string) (string, error) {
	check := func(p string) error {
		// Resolve symlinks within the container: an absolute link target
		// is relative to the container root, not ours.
		host, err := Resolve(root, p)
		if err != nil {
			return err
		}
		fi, err := os.Stat(host)
		if err != nil {
			return err
		}
		if fi.IsDir() {
			return syscall.EACCES
		}
		if fi.Mode()&0o111 == 0 {
			return syscall.EACCES
		}
		return nil
	}
	if strings.Contains(name, "/") {
		p := name
		if !path.IsAbs(p) {
			p = path.Join(cwd, p)
		}
		if err := check(p); err != nil {
			return "", ExecFailure(name, err)
		}
		return p, nil
	}
	var denied error
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		if !path.IsAbs(dir) {
			dir = path.Join(cwd, dir)
		}
		p := path.Join(dir, name)
		err := check(p)
		if err == nil {
			return p, nil
		}
		if errors.Is(err, syscall.EACCES) && denied == nil {
			denied = err
		}
	}
	if denied != nil {
		return "", ExecFailure(name, denied)
	}
	return "", Fail(guestspec.ExitNotFound, "exec: %q: executable file not found in $PATH", name)
}

// Resolve is where path p of the container whose root is root is, with the
// symlinks on the way, the last one's too, followed as the container would
// follow them: what they name is below root. What the last component names
// need not be there.
func Resolve(root, p string) (string, error) {
	if root == "/" {
		return path.Clean("/" + p), nil // the kernel follows them so
	}
	rest, at, hops := path.Clean("/"+p), "/", 0
	for rest != "/" && rest != "" {
		var name string
		name, rest, _ = strings.Cut(strings.TrimPrefix(rest, "/"), "/")
		next := path.Join(at, name)
		target, err := os.Readlink(filepath.Join(root, next))
		switch {
		case err == nil:
			if hops++; hops > 40 {
				return "", syscall.ELOOP
			}
			if !path.IsAbs(target) {
				target = path.Join(at, target)
			}
			// A link climbing out of the root stays at the root, as with
			// chroot.
			rest, at = path.Clean("/"+target+"/"+rest), "/"
		case errors.Is(err, syscall.EINVAL): // not a link
			at = next
		case errors.Is(err, syscall.ENOENT) && strings.Trim(rest, "/") == "":
			at = next
		default:
			return "", err
		}
	}
	return filepath.Join(root, at), nil
}

// ExecFailure is why the command name could not be run, with Docker's words
// and exit code.
func ExecFailure(name string, err error) error {
	switch {
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ENOTDIR):
		return Fail(guestspec.ExitNotFound, "exec: %q: no such file or directory", name)
	default:
		return Fail(guestspec.ExitCannotInvoke, "exec: %q: %v", name, err)
	}
}
