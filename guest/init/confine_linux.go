//go:build linux

package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// confinement is what a process of the container is held to, whoever its
// user and whatever it runs.
type confinement struct {
	// caps bounds its capabilities; nil leaves it every one that init's
	// children may have: see protectInit.
	caps            *guestspec.Caps
	noNewPrivileges bool
	rlimits         []guestspec.Rlimit
}

func confinementOf(spec *guestspec.Spec) confinement {
	return confinement{spec.Caps, spec.NoNewPrivileges, spec.Rlimits}
}

// forkExec starts a process, as syscall.ForkExec does.
type forkExec func(exe string, args []string, attr *syscall.ProcAttr) (int, error)

// start starts a process that is held to c with fork, on a thread that is.
//
// A process gets the bounding set and no_new_privs of the thread that
// forks it. What it execs as root has the capabilities of the bounding set
// and no others; as another user, none. The thread itself keeps init's
// capabilities, which the fork needs for the process's user, cgroup and
// namespace, and ends once it has forked, since neither can be undone.
func (c confinement) start(fork forkExec, exe string, args []string, attr *syscall.ProcAttr) (pid int, err error) {
	if len(c.rlimits) > 0 {
		fork = limited(fork, c.rlimits)
	}
	if c.caps == nil && !c.noNewPrivileges {
		return fork(exe, args, attr)
	}
	onThreadOfItsOwn(func() {
		if err = c.apply(); err == nil {
			pid, err = fork(exe, args, attr)
		}
	})
	return pid, err
}

func (c confinement) apply() error {
	if c.caps != nil {
		for n := range 64 {
			if *c.caps>>n&1 != 0 {
				continue
			}
			err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(n), 0, 0, 0)
			if errors.Is(err, unix.EINVAL) {
				break // past the kernel's last
			}
			if err != nil {
				return fmt.Errorf("dropping capability %d: %w", n, err)
			}
		}
	}
	if c.noNewPrivileges {
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			return fmt.Errorf("setting no_new_privs: %w", err)
		}
	}
	return nil
}

// onThreadOfItsOwn runs f on a thread that nothing else runs on, and that
// ends with f. It is never the process's first: that one cannot end, and is
// the one /proc/1 shows.
func onThreadOfItsOwn(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread() // and never unlocked, so the thread ends
		if unix.Gettid() == os.Getpid() {
			onThreadOfItsOwn(f) // on another, while this one is taken
			runtime.UnlockOSThread()
			return
		}
		f()
	}()
	<-done
}

// confinePaths hides the spec's MaskedPaths from the container and makes
// its ReadonlyPaths read-only, as runc does: those that exist. It is called
// before enterRoot, once everything else is mounted.
func confinePaths(spec *guestspec.Spec) error {
	for _, name := range spec.MaskedPaths {
		p, fi, err := confinedPath(name)
		if err != nil {
			return err
		}
		if fi == nil {
			continue
		}
		if fi.IsDir() {
			err = syscall.Mount("tmpfs", p, "tmpfs", syscall.MS_RDONLY, "size=4k,nr_inodes=1")
		} else {
			err = syscall.Mount(filepath.Join(root, "dev/null"), p, "", syscall.MS_BIND, "")
		}
		if err != nil {
			return fmt.Errorf("hiding %s: %w", name, err)
		}
	}
	for _, name := range spec.ReadonlyPaths {
		p, fi, err := confinedPath(name)
		if err != nil {
			return err
		}
		if fi == nil {
			continue
		}
		if err := syscall.Mount(p, p, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return fmt.Errorf("binding %s: %w", name, err)
		}
		if err := remountReadOnly(p); err != nil {
			return fmt.Errorf("making %s read-only: %w", name, err)
		}
	}
	return nil
}

// confinedPath is where the container's path name is, and what is there:
// nil if nothing is.
func confinedPath(name string) (string, os.FileInfo, error) {
	p, err := resolveIn(name)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	fi, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return p, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return p, fi, nil
}

// remountReadOnly makes the mount at p read-only, and keeps its other flags.
func remountReadOnly(p string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return err
	}
	// statfs's flags for these are mount's.
	const keep = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME | syscall.MS_NODIRATIME
	flags := uintptr(st.Flags) & keep
	return syscall.Mount("", p, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY|flags, "")
}

// makeRootReadOnly makes the container's root read-only, and with it, as
// Docker does, the files bindEtc bound in it.
func makeRootReadOnly(spec *guestspec.Spec) error {
	for _, name := range etcFiles {
		target := "/etc/" + name
		if mountedOver(spec, target) {
			continue
		}
		p, err := resolveIn(target)
		if err == nil {
			err = remountReadOnly(p)
		}
		// EINVAL says nothing is mounted there: bindEtc had no such file.
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("making %s read-only: %w", target, err)
		}
	}
	if err := remountReadOnly(root); err != nil {
		return fmt.Errorf("making the root file system read-only: %w", err)
	}
	return nil
}

// networkSysctls sets what Docker sets in a container's network: users
// other than root may bind ports below 1024, and ping.
func networkSysctls() {
	for _, s := range [][2]string{
		{"net.ipv4.ip_unprivileged_port_start", "0"},
		{"net.ipv4.ping_group_range", "0 2147483647"},
	} {
		if err := writeSysctl(s[0], s[1]); err != nil {
			logf("sysctl %s: %v", s[0], err)
		}
	}
}

// containerSysctls sets those the container asked for.
func containerSysctls(spec *guestspec.Spec) error {
	for _, name := range slices.Sorted(maps.Keys(spec.Sysctls)) {
		if err := writeSysctl(name, spec.Sysctls[name]); err != nil {
			return fail(guestspec.ExitRuntime, "--sysctl %s: %v", name, err)
		}
	}
	return nil
}

// writeSysctl sets the kernel parameter name, as sysctl names it: its parts
// separated by dots, or by slashes if the first separator is one, so that
// an interface's name can have a dot in it.
func writeSysctl(name, value string) error {
	if i := strings.IndexAny(name, "./"); i >= 0 && name[i] == '.' {
		name = strings.ReplaceAll(name, ".", "/")
	}
	p := filepath.Join(root, "proc/sys", name)
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(value)
	return err
}
