//go:build linux

package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// confinement is what a process of the container is held to, whoever its
// user and whatever it runs. Its forkExec starts the process so: in
// fork_linux.go.
//
// What the process execs as root has the capabilities of its bounding set
// and no others; as another user, none.
type confinement struct {
	// caps bounds its capabilities; nil leaves it every one.
	caps            *guestspec.Caps
	noNewPrivileges bool
	rlimits         []guestspec.Rlimit
	// filter is its seccomp filter, or nil for none.
	filter *seccompFilter
	// root, if not 0, is an O_PATH descriptor of the directory it starts
	// in as its root, before it unshares its namespaces: a member init's,
	// the initramfs's. Init's fds 0 to 2 are never one.
	root int
	// mntns, if not 0, is a descriptor of the mount namespace it joins
	// first: an exec's, the container's.
	mntns int
	// mounts are made in the mount namespace it was cloned into, once it
	// has unshared the rest: the container's process's /proc.
	mounts []mountOp
}

// mountOp is a mount, or with detach the taking away of one, that a
// process makes in its own mount namespace before it execs. With move, it
// moves the detached mount fd holds onto target instead. An optional one
// that fails is passed over.
type mountOp struct {
	source, target, fstype, data string
	flags                        uintptr
	detach                       bool
	move                         bool
	fd                           int
	optional                     bool
}

func confinementOf(spec *guestspec.Spec) confinement {
	return confinement{caps: spec.Caps, noNewPrivileges: spec.NoNewPrivileges, rlimits: spec.Rlimits, filter: containerSeccomp}
}

// containerMounts are the mounts the container's process makes as it
// starts, in the mount namespace it is cloned into with a PID namespace of
// its own, in which it is PID 1, as Docker's is: a /proc of its PID
// namespace in place of init's, hidden and read-only where confinePaths
// says. Its other mounts are init's, copied as it is cloned. "/" goes
// rslave first, as runc has it, so that nothing it mounts reaches init.
var containerMounts []mountOp

// procMounts are the mounts that give the container a /proc of its own,
// before procPaths' masks.
func procMounts() []mountOp {
	const nosuid, nodev, noexec = syscall.MS_NOSUID, syscall.MS_NODEV, syscall.MS_NOEXEC
	return []mountOp{
		{target: "/", flags: syscall.MS_REC | syscall.MS_SLAVE},
		{target: "/proc", detach: true},
		{source: "proc", target: "/proc", fstype: "proc", flags: nosuid | nodev | noexec},
	}
}

// inProc reports whether the container's path name is /proc or below it,
// where the container's own /proc goes.
func inProc(name string) bool {
	name = path.Clean("/" + name)
	return name == "/proc" || strings.HasPrefix(name, "/proc/")
}

// forkExec starts a process, as syscall.ForkExec does.
type forkExec func(exe string, args []string, attr *syscall.ProcAttr) (int, error)

// confinePaths hides the spec's MaskedPaths from the container and makes
// its ReadonlyPaths read-only, as runc does: those that exist. It is called
// before enterRoot, once everything else is mounted. Those outside /proc it
// mounts in init's namespace, which the container's process copies; those
// in /proc, whose /proc is its own, it sets in containerMounts, for the
// process to make over that /proc as it starts. Init's own /proc stays as
// it is.
func confinePaths(spec *guestspec.Spec) error {
	ops := procMounts()
	for _, name := range spec.MaskedPaths {
		p, fi, err := confinedPath(name)
		if err != nil {
			return err
		}
		if fi == nil {
			continue
		}
		var op mountOp
		if fi.IsDir() {
			op = mountOp{source: "tmpfs", fstype: "tmpfs", flags: syscall.MS_RDONLY, data: "size=4k,nr_inodes=1"}
		} else {
			op = mountOp{source: "/dev/null", flags: syscall.MS_BIND}
		}
		if inProc(name) {
			op.target = path.Clean("/" + name)
			ops = append(ops, op)
			continue
		}
		if !fi.IsDir() {
			op.source = filepath.Join(root, "dev/null")
		}
		if err := syscall.Mount(op.source, p, op.fstype, op.flags, op.data); err != nil {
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
		if inProc(name) {
			// The container's /proc is mounted as init's is, so its flags
			// are those init's has here.
			flags, err := readOnlyFlags(p)
			if err != nil {
				return fmt.Errorf("making %s read-only: %w", name, err)
			}
			target := path.Clean("/" + name)
			ops = append(ops,
				mountOp{source: target, target: target, flags: syscall.MS_BIND | syscall.MS_REC},
				mountOp{target: target, flags: flags})
			continue
		}
		if err := syscall.Mount(p, p, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return fmt.Errorf("binding %s: %w", name, err)
		}
		if err := remountReadOnly(p); err != nil {
			return fmt.Errorf("making %s read-only: %w", name, err)
		}
	}
	containerMounts = ops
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
	flags, err := readOnlyFlags(p)
	if err != nil {
		return err
	}
	return syscall.Mount("", p, "", flags, "")
}

// readOnlyFlags are the flags of a remount that makes the mount at p
// read-only and keeps its other flags.
func readOnlyFlags(p string) (uintptr, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return 0, err
	}
	// statfs's flags for these are mount's.
	const keep = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME | syscall.MS_NODIRATIME
	return syscall.MS_BIND | syscall.MS_REMOUNT | syscall.MS_RDONLY | uintptr(st.Flags)&keep, nil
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
