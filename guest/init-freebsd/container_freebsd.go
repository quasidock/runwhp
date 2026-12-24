package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/ufs"
)

const (
	// root is where the container's root is mounted.
	root = "/c"
	// rescueDir is where the rescue disk is.
	rescueDir = "/r"
	// volumesDir is where the volumes' disks are, each at its number, on a
	// tmpfs.
	volumesDir = "/v"

	// clockWait bounds how long the process waits for the host's time.
	clockWait = 500 * time.Millisecond
)

// mounted are the mount points to unmount as init ends, in order.
var (
	mountMu sync.Mutex
	mounted []string
)

func mountAt(fs, from, dir string, flags int, more ...param) error {
	mountMu.Lock()
	defer mountMu.Unlock()
	if err := mount(fs, from, dir, flags, more...); err != nil {
		return err
	}
	mounted = append(mounted, dir)
	return nil
}

// unmountAll unmounts what init mounted, last first, which writes what is
// left to write and marks each file system clean. What is still in use as
// the last processes go is waited for, and then taken from them.
func unmountAll() {
	mountMu.Lock()
	defer mountMu.Unlock()
	for _, dir := range slices.Backward(mounted) {
		if dir == root {
			points.restore() // nothing is mounted in it any more
		}
		err := unix.Unmount(dir, 0)
		for deadline := time.Now().Add(2 * time.Second); isBusy(err) && time.Now().Before(deadline); {
			time.Sleep(2 * time.Millisecond)
			err = unix.Unmount(dir, 0)
		}
		if err != nil {
			debugf("unmounting %s: %v; by force", dir, err)
			err = unix.Unmount(dir, mntForce)
		}
		if err != nil {
			logf("unmounting %s: %v", dir, err)
		}
	}
	mounted = nil
}

// prepareDisks has the rescue program make and check the file systems the
// host asks for.
func prepareDisks(spec *guestspec.Spec, devs map[string]string) error {
	b := spec.FreeBSD
	if b == nil || len(b.Format)+len(b.Check)+len(b.Trim) == 0 {
		return nil
	}
	dev := devs[guestspec.RescueSerial]
	if dev == "" {
		return errors.New("there is no rescue disk")
	}
	if err := mountAt("cd9660", dev, rescueDir, mntReadOnly); err != nil {
		return err
	}
	for _, s := range b.Format {
		// Without soft updates (-u): with them, a file that was synced loses
		// its name if the machine stops before the next flush, up to 30 s
		// later, when its directory has just grown within a block. Names
		// are then written at once, which costs little where the disk is
		// the host's memory, and nothing for a root that is thrown away,
		// which is mounted async. One inode for 32 KiB, 2 million in 64 GiB:
		// fsck_ffs reads them all after the machine was stopped. With -t the
		// disk is told what is freed, for the host to have the space back.
		err := rescue("newfs", "-u", "-n", "-t", "-i", "32768", devs[s])
		if err == nil {
			err = initInodes(devs[s])
		}
		if err != nil {
			return fmt.Errorf("making a file system on disk %s: %w", s, err)
		}
	}
	for _, s := range b.Check {
		if err := rescue("fsck_ffs", "-p", devs[s]); err != nil {
			logf("%v; checking it in full", err)
			if err := rescue("fsck_ffs", "-y", devs[s]); err != nil {
				return fmt.Errorf("checking the file system on disk %s: %w", s, err)
			}
		}
	}
	for _, s := range b.Trim {
		if err := rescue("tunefs", "-t", "enable", devs[s]); err != nil {
			logf("disk %s keeps the space of what is deleted: %v", s, err)
		}
	}
	debugf("disks made: %v, checked: %v, to trim: %v", b.Format, b.Check, b.Trim)
	return nil
}

// initInodes does what ufs.InitInodes says to the new file system on dev.
func initInodes(dev string) error {
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = ufs.InitInodes(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// rescue runs one of the rescue program's commands, which it knows by the
// name it is started with.
func rescue(name string, args ...string) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	_, done, err := children.Start(func() (int, error) {
		return syscall.ForkExec(filepath.Join(rescueDir, guestspec.RescueFile), append([]string{name}, args...),
			&syscall.ProcAttr{Files: []uintptr{0, w.Fd(), w.Fd()}, Env: []string{"PATH=/"}})
	})
	w.Close()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	out, _ := io.ReadAll(io.LimitReader(r, 64<<10))
	debugf("%s %s: %s", name, strings.Join(args, " "), out)
	if code := guestproc.ExitCode(<-done); code != 0 {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		return fmt.Errorf("%s %s exited with %d: %s", name, strings.Join(args, " "), code, strings.Join(lines[max(len(lines)-5, 0):], "; "))
	}
	return nil
}

// inRoot is where path p of the container is.
func inRoot(p string) (string, error) { return guestproc.Resolve(root, p) }

// makeDir makes directory p of the container, and those above it, and
// returns where it is.
func makeDir(p string) (string, error) {
	at := "/"
	host := root
	for _, name := range strings.Split(strings.Trim(path.Clean("/"+p), "/"), "/") {
		if name == "" {
			break
		}
		at = path.Join(at, name)
		var err error
		if host, err = inRoot(at); err != nil {
			return "", err
		}
		switch err := os.Mkdir(host, 0o755); {
		case err == nil:
			points.add(host)
		case !errors.Is(err, os.ErrExist):
			return "", err
		}
	}
	return host, nil
}

// mountPoints are what init makes in the container's root to mount on,
// where the image has nothing.
type mountPoints struct {
	noting bool
	made   []string // below the root, those above others first
	// etc are the files init has written, by their paths, for restore to
	// give back as the image has them.
	etc map[string]string
	// base is the disk of the image's root.
	base string
}

// points are those of a build's step (Spec.HideMountPoints), which are no
// part of its layer. The root it leaves, which the next step starts from,
// is to have what the layer says.
var points mountPoints

func (m *mountPoints) add(host string) {
	if m.noting {
		m.made = append(m.made, strings.TrimPrefix(host, root+"/"))
	}
}

// restore takes out of the root what init put there and nothing uses.
func (m *mountPoints) restore() {
	for _, p := range slices.Backward(m.made) {
		if err := os.Remove(filepath.Join(root, p)); err != nil {
			debugf("the mount point /%s stays: %v", p, err)
		}
	}
	if len(m.etc) == 0 {
		return
	}
	// It was unmounted before the root.
	if err := mount("ufs", m.base, baseDir, mntReadOnly|mntNoAtime); err != nil {
		logf("restoring /etc: %v", err)
	}
	defer unix.Unmount(baseDir, 0)
	for p := range m.etc {
		host, err := inRoot(p)
		if err == nil {
			err = os.Remove(host)
		}
		if err != nil {
			debugf("%s stays: %v", p, err)
			continue
		}
		old, err := guestproc.Resolve(baseDir, p)
		if err == nil {
			if _, err = os.Lstat(old); err == nil {
				err = copyEntry(old, host, map[uint64]string{})
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			logf("%s as the image has it: %v", p, err)
		}
	}
}

// runContainer makes the container and runs its process.
func runContainer(spec *guestspec.Spec, devs map[string]string, ctl *controller) (guestspec.Status, error) {
	var none guestspec.Status
	if len(spec.Args) == 0 {
		return none, fail(guestspec.ExitRuntime, "no command specified")
	}
	// The streams, while the container is made: each is a round trip.
	want := []string{guestspec.PortStdout, guestspec.PortStderr}
	if spec.Stdin {
		want = append(want, guestspec.PortStdin)
	}
	streams := map[string]*os.File{}
	streamsErr := make(chan error, 1)
	go func() {
		for _, name := range want {
			f, err := openStream(name)
			if err != nil {
				streamsErr <- err
				return
			}
			streams[name] = f
		}
		streamsErr <- nil
	}()

	shares, err := mountRoot(spec, devs)
	if err != nil {
		return none, err
	}
	if err := writeEtc(spec); err != nil {
		return none, err
	}
	jid, err := makeJail(spec)
	if err != nil {
		return none, err
	}
	ctl.mu.Lock()
	ctl.jail = jid
	ctl.mu.Unlock()
	debugf("the container's jail is %d", jid)
	if shares != nil && spec.Watch {
		serveWatch(shares, jid)
	}
	startRootServer(devs[guestspec.BaseSerial])
	if err := <-streamsErr; err != nil {
		return none, err
	}
	status, err := runProcess(spec, jid, streams, ctl)
	// The jail ends with its first process, as a container does, or without
	// one: it holds the root it is in.
	if rerr := jailRemove(jid); rerr != nil && !errors.Is(rerr, unix.EINVAL) {
		logf("removing the container's jail: %v", rerr)
	}
	for _, name := range want[:2] {
		finish(streams[name])
	}
	debugf("the output has reached the host")
	if err == nil && spec.StepEnd {
		// The host reads what the step changed, and then ends the guest.
		ctl.send(guestspec.Event{Exited: true, Exit: status.Exit})
		<-ctl.shutdown
		debugf("shutting down")
	}
	return status, err
}

// mountRoot mounts the container's root, its /dev, its volumes, its tmpfs
// mounts and its host folders, whose requests the pump it returns passes on.
func mountRoot(spec *guestspec.Spec, devs map[string]string) (shares *pump, err error) {
	dev := devs[guestspec.RootSerial]
	if dev == "" {
		return nil, errors.New("there is no root disk")
	}
	flags := mntNoAtime
	if !spec.KeepLayer {
		flags |= mntAsync // thrown away after the run
	}
	if err := mountAt("ufs", dev, root, flags); err != nil {
		return nil, err
	}
	debugf("root mounted from %s", dev)
	if spec.Volumes > 0 || spec.FreeBSD.Extra > 0 {
		if err := mountAt("tmpfs", "", volumesDir, 0); err != nil {
			return nil, err
		}
	}
	for i := range spec.FreeBSD.Extra {
		if err := os.Mkdir(extraDir(i), 0o700); err != nil {
			return nil, err
		}
		if err := mountAt("ufs", devs[guestspec.ExtraSerial(i)], extraDir(i), mntReadOnly|mntNoAtime); err != nil {
			return nil, err
		}
	}
	points.noting = spec.HideMountPoints
	defer func() { points.noting = false }()
	if slices.ContainsFunc(spec.Mounts, func(m guestspec.Mount) bool {
		return m.Kind == guestspec.MountBind || m.Init != nil && m.Init.Seed != nil && m.Init.Seed.Kind == guestspec.MountBind
	}) {
		owner, err := bindOwner(spec)
		if err != nil {
			return nil, err
		}
		if shares, err = mountShares(spec, owner); err != nil {
			return nil, err
		}
	}
	for _, m := range spec.Mounts {
		if err := mountOne(spec, m, devs); err != nil {
			return nil, fail(guestspec.ExitRuntime, "%s: %v", m.Target, err)
		}
	}
	dir, err := makeDir("/dev")
	if err != nil {
		return nil, err
	}
	if err := addDeviceRules(); err != nil {
		return nil, err
	}
	return shares, mountAt("devfs", "", dir, 0, text("ruleset", fmt.Sprint(containerRules)))
}

func mountOne(spec *guestspec.Spec, m guestspec.Mount, devs map[string]string) error {
	if m.Kind == guestspec.MountBind || m.Kind == guestspec.MountLayers {
		return bindShare(m)
	}
	target, err := makeDir(m.Target)
	if err != nil {
		return err
	}
	switch m.Kind {
	case guestspec.MountAnon:
		// A directory of the writable layer, with what the image has.
		return nil
	case guestspec.MountTmpfs:
		flags, opts := tmpfsOptions(m.Options)
		return mountAt("tmpfs", "", target, flags, opts...)
	case guestspec.MountVolume:
		if slices.Contains(spec.SharedVolumes, m.Volume) {
			return mountServedVolume(spec, m, target)
		}
		dev := devs[guestspec.VolumeSerial(m.Volume)]
		if dev == "" {
			return fmt.Errorf("volume %s has no disk", m.Name)
		}
		// Mounted aside first, to be filled from what the image has where
		// it goes.
		aside := filepath.Join(volumesDir, fmt.Sprint(m.Volume))
		if err := os.Mkdir(aside, 0o700); err != nil {
			return err
		}
		if err := mount("ufs", dev, aside, mntNoAtime); err != nil {
			return err
		}
		in := m.Init
		if in != nil && !slices.Contains(spec.FreeBSD.Format, guestspec.VolumeSerial(m.Volume)) {
			in = nil // it is not new
		}
		switch {
		case in != nil && in.Seed != nil:
			var from string
			if from, err = shareSource(*in.Seed); err == nil {
				err = fillVolume(from, aside)
			}
		case in != nil:
			if err = os.Chown(aside, in.UID, in.GID); err == nil {
				err = unix.Chmod(aside, in.Mode)
			}
		case !m.NoCopy:
			err = fillVolume(target, aside)
		}
		if uerr := unix.Unmount(aside, 0); err == nil {
			err = uerr
		}
		if err != nil {
			return fmt.Errorf("filling volume %s: %w", m.Name, err)
		}
		flags := mntNoAtime
		if m.ReadOnly {
			flags |= mntReadOnly
		}
		return mountAt("ufs", dev, target, flags)
	}
	return fmt.Errorf("a FreeBSD container has no mounts of kind %q", m.Kind)
}

// tmpfsOptions are a tmpfs mount's flags and options, from those Linux's
// mount takes, as Spec has them.
func tmpfsOptions(options string) (flags int, params []param) {
	for o := range strings.SplitSeq(options, ",") {
		name, value, _ := strings.Cut(o, "=")
		switch name {
		case "ro":
			flags |= mntReadOnly
		case "noexec":
			flags |= mntNoExec
		case "nosuid":
			flags |= mntNoSUID
		case "size", "mode", "uid", "gid":
			params = append(params, text(name, value))
		case "nr_inodes":
			params = append(params, text("inodes", value))
		}
	}
	return flags, params
}

// etcFiles are the container's /etc/hosts and /etc/resolv.conf, which are
// the host's to say, by their paths.
func etcFiles(spec *guestspec.Spec) map[string]string {
	files := map[string]string{}
	if spec.Hostname != "" || len(spec.Hosts) > 0 {
		files["/etc/hosts"] = guestproc.HostsFile(spec)
	}
	if spec.Resolv != nil {
		files["/etc/resolv.conf"] = guestproc.ResolvFile(spec.Resolv, false)
	}
	return files
}

// writeEtc writes etcFiles, in the container's writable layer.
func writeEtc(spec *guestspec.Spec) error {
	files := etcFiles(spec)
	if spec.StepEnd {
		points.etc = files
	}
	if len(files) == 0 {
		return nil
	}
	if _, err := makeDir("/etc"); err != nil {
		return err
	}
	for p, content := range files {
		host, err := inRoot(p)
		if err == nil {
			err = os.WriteFile(host, []byte(content), 0o644)
		}
		if err != nil {
			return fail(guestspec.ExitRuntime, "writing %s: %v", p, err)
		}
	}
	return nil
}

// makeJail makes the container's jail, and returns its number. It is in a
// jail of its own, which has a network stack of its own, with the
// container's network device: the container uses that stack, but cannot
// change it, as a container without CAP_NET_ADMIN cannot on Linux.
func makeJail(spec *guestspec.Spec) (int, error) {
	netJail, err := jailSet(text("name", "net"), text("path", "/"), text("host.hostname", "net"), flag("persist"), number("vnet", jailNew),
		number("children.max", 1), number("enforce_statfs", 0), number("devfs_ruleset", containerRules),
		number("sysvmsg", jailNew), number("sysvsem", jailNew), number("sysvshm", jailNew),
		flag("allow.raw_sockets"), flag("allow.chflags"), flag("allow.mlock"), flag("allow.set_hostname"))
	if err != nil {
		return 0, fmt.Errorf("making the network's jail: %w", err)
	}
	h := netHelperSpec{Networks: spec.Networks}
	for _, n := range spec.Networks {
		name, err := interfaceWith(n.MAC)
		if err != nil {
			return 0, err
		}
		if err := moveToJail(name, netJail); err != nil {
			return 0, err
		}
		h.Interfaces = append(h.Interfaces, name)
	}
	h.Hostname, h.Domainname = spec.Hostname, spec.Domainname
	jid, err := runNetHelper(h, netJail)
	if err == nil {
		netJailOf(spec, netJail)
	}
	return jid, err
}

// The helper runs in the network's jail: only a process in it reaches its
// network stack. It brings the network up and makes the container's jail,
// which so shares the stack.
const netHelperArg = "net-helper"

type netHelperSpec struct {
	Networks             []guestspec.Network
	Interfaces           []string // the networks', as the kernel names them
	Hostname, Domainname string
}

type netHelperReply struct {
	Jail  int
	Error string
}

func runNetHelper(h netHelperSpec, jid int) (int, error) {
	arg, _ := json.Marshal(h)
	r, w, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	_, done, err := children.Start(func() (int, error) {
		return syscall.ForkExec("/init", []string{"init", netHelperArg, string(arg)},
			&syscall.ProcAttr{Files: []uintptr{0, w.Fd(), w.Fd()}, Sys: &syscall.SysProcAttr{Jail: jid}})
	})
	w.Close()
	if err != nil {
		return 0, fmt.Errorf("starting the network helper: %w", err)
	}
	out, _ := io.ReadAll(r)
	code := guestproc.ExitCode(<-done)
	var reply netHelperReply
	if err := json.Unmarshal(out, &reply); err != nil {
		return 0, fmt.Errorf("the network helper exited with %d: %s", code, out)
	}
	if reply.Error != "" {
		return 0, errors.New(reply.Error)
	}
	return reply.Jail, nil
}

func netHelper() {
	jid, err := setUpNetwork(os.Args[2])
	reply := netHelperReply{Jail: jid}
	if err != nil {
		reply.Error = err.Error()
	}
	json.NewEncoder(os.Stdout).Encode(reply)
}

func setUpNetwork(arg string) (int, error) {
	var h netHelperSpec
	if err := json.Unmarshal([]byte(arg), &h); err != nil {
		return 0, err
	}
	if err := configure("lo0", netip.MustParsePrefix("127.0.0.1/8"), 0); err != nil {
		return 0, err
	}
	if err := widenTCP(); err != nil {
		return 0, err
	}
	for i, n := range h.Networks {
		if err := joinNetwork(h.Interfaces[i], n); err != nil {
			return 0, err
		}
	}
	params := []param{text("name", "container"), text("path", root), flag("persist"), text("host.hostname", h.Hostname),
		number("ip4", jailShare), number("ip6", jailShare), number("enforce_statfs", 1), number("devfs_ruleset", containerRules),
		number("sysvmsg", jailNew), number("sysvsem", jailNew), number("sysvshm", jailNew),
		flag("allow.raw_sockets"), flag("allow.chflags"), flag("allow.mlock")}
	if h.Domainname != "" {
		params = append(params, text("host.domainname", h.Domainname))
	}
	jid, err := jailSet(params...)
	if err != nil {
		return 0, fmt.Errorf("making the container's jail: %w", err)
	}
	return jid, nil
}

// joinNetwork sets up interface name for network n: its addresses, and the
// default routes n has gateways for. One without an IPv6 address has IPv6
// turned off, as Docker turns it off on a network without.
func joinNetwork(name string, n guestspec.Network) error {
	if n.Name != "" && n.Name != name {
		if err := renameInterface(name, n.Name); err != nil {
			return err
		}
		name = n.Name
	}
	if err := setIPv6(name, n.Address6 != ""); err != nil {
		return err
	}
	var a netip.Prefix // none on a network of IPv6 alone
	var err error
	if n.Address != "" {
		if a, err = netip.ParsePrefix(n.Address); err != nil {
			return err
		}
	}
	if err := configure(name, a, n.MTU); err != nil {
		return err
	}
	if n.Address6 != "" {
		a, err := netip.ParsePrefix(n.Address6)
		if err == nil {
			err = addIPv6(name, a)
		}
		if err != nil {
			return err
		}
	}
	for _, g := range []string{n.Gateway, n.Gateway6} {
		if g == "" {
			continue
		}
		gw, err := netip.ParseAddr(g)
		if err == nil {
			err = defaultRoute(gw)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// runProcess starts the container's process in jail jid, waits for it,
// kills whatever it left behind, and waits for the last of its output to
// reach the host.
func runProcess(spec *guestspec.Spec, jid int, ports map[string]*os.File, ctl *controller) (guestspec.Status, error) {
	var none guestspec.Status
	user, err := guestproc.ResolveUser(root, spec)
	if err != nil {
		return none, err
	}
	if spec.WaitStart {
		ctl.send(guestspec.Event{Ready: true})
		if sig := ctl.waitStart(); sig != 0 {
			debugf("ended by signal %d before it started", sig)
			return guestspec.Status{Exit: guestspec.ExitSignalBase + sig}, nil
		}
	}
	if spec.ClockSync {
		// The time comes as the control stream opens.
		select {
		case <-ctl.clockSet:
		case <-time.After(clockWait):
			logf("no time from the host within %v; starting with the boot clock", clockWait)
		}
	}
	env := guestproc.Env(spec.Env, spec.Hostname, user, spec.TTY)
	cwd := spec.Cwd
	if cwd == "" {
		cwd = "/"
	}
	if !path.IsAbs(cwd) {
		return none, fail(guestspec.ExitRuntime, "working directory %q is not absolute", cwd)
	}
	if _, err := makeDir(cwd); err != nil {
		return none, fail(guestspec.ExitRuntime, "creating working directory %s: %v", cwd, err)
	}
	exe, err := guestproc.LookPath(root, spec.Args[0], cwd, guestproc.LookupEnv(env, "PATH"))
	if err != nil {
		return none, err
	}
	streams, err := guestproc.NewStdio(spec, ports, user.UID, terminals)
	if err != nil {
		return none, err
	}
	ctl.setTerminal(streams.Master)
	attr := &syscall.ProcAttr{
		Dir:   cwd,
		Env:   env,
		Files: streams.FDs(),
		Sys: &syscall.SysProcAttr{
			Jail:       jid,
			Credential: credential(user.UID, user.GID, user.Groups),
			Setsid:     true,
			Setctty:    spec.TTY,
			Ctty:       0,
		},
	}
	if spec.ReadOnly {
		// All init and the image's files needed is there.
		if err := mount("ufs", "", root, mntUpdate|mntReadOnly|mntNoAtime, flag("ro")); err != nil {
			return none, fail(guestspec.ExitRuntime, "making the root read-only: %v", err)
		}
	}
	debugf("exec %q as %d:%d in %s", spec.Args, user.UID, user.GID, cwd)
	pid, done, err := children.Start(func() (int, error) { return startProcess(exe, spec.Args, attr, spec.Rlimits) })
	streams.Started(err)
	if err != nil {
		return none, guestproc.ExecFailure(spec.Args[0], err)
	}
	ctl.start(pid)
	ctl.send(guestspec.Event{Started: true, Pid: pid})
	execs := startExecServer(spec, jid)

	status := guestspec.Status{Exit: guestproc.ExitCode(<-done)}
	debugf("the process exited with %d", status.Exit)
	ctl.exited()
	syscall.Kill(-1, syscall.SIGKILL)
	if !children.WaitIdle(time.Now().Add(2 * time.Second)) {
		logf("some processes did not exit after SIGKILL")
	}
	ctl.send(guestspec.Event{Ended: true})
	execs.Wait(2 * time.Second)
	if !streams.Wait(2 * time.Second) {
		logf("some process still has the container's output open; reporting without it")
	}
	return status, nil
}

// credential is a user and its groups as ForkExec takes them here: the
// system call it sets the groups with, FreeBSD 14's, takes the first of them
// for the user's own group.
func credential(uid, gid uint32, groups []uint32) *syscall.Credential {
	return &syscall.Credential{Uid: uid, Gid: gid, Groups: append([]uint32{gid}, groups...)}
}

// startExecServer serves runwhp exec in jail jid.
func startExecServer(spec *guestspec.Spec, jid int) *guestproc.ExecServer {
	accept, err := listen(guestspec.ExecPort)
	if err != nil {
		logf("runwhp exec is not available: %v", err)
		return nil
	}
	s := &guestproc.ExecServer{Spec: spec, Root: root, Children: children, Terminal: terminals, Close: closeSent,
		Start: func(ex *guestspec.Exec, exe string, attr *syscall.ProcAttr) (int, error) {
			attr.Sys.Jail = jid
			c := attr.Sys.Credential
			attr.Sys.Credential = credential(c.Uid, c.Gid, c.Groups)
			return startProcess(exe, ex.Args, attr, spec.Rlimits)
		}}
	s.Serve(accept)
	return s
}
