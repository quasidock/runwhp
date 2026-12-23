//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openPath(t *testing.T, dir string) int {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

func TestForkExecRoot(t *testing.T) {
	// Below an empty root, there is no /bin/sh to run.
	empty := openPath(t, t.TempDir())
	_, err := confinement{root: empty}.forkExec("/bin/sh", []string{"sh", "-c", "true"}, &syscall.ProcAttr{})
	if !errors.Is(err, syscall.ENOENT) {
		t.Fatalf("below an empty root: %v", err)
	}
	// In a PID namespace of its own, below this root, it is pid 1; not in
	// a container without the capability.
	sys := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID, Unshareflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWUTS}
	if _, done, err := children.Start(func() (int, error) {
		return confinement{}.forkExec("/bin/true", []string{"true"}, &syscall.ProcAttr{Sys: sys})
	}); err != nil {
		t.Skipf("no namespaces here: %v", err)
	} else {
		waitExit(t, done)
	}
	out, code := forkSh(t, confinement{root: openPath(t, "/")}, &syscall.ProcAttr{Sys: sys}, `echo $$; hostname m1 && hostname`)
	if code != 0 || out != "1\nm1\n" {
		t.Fatalf("exit %d, %q", code, out)
	}
	if h, _ := os.Hostname(); h == "m1" {
		t.Error("the child's hostname is init's")
	}
}

// fakeSys makes a /sys with one virtio disk, vdc, at 0000:00:05.0, bound
// to its driver, and returns a hotplug on it.
func fakeSys(t *testing.T, ext4 ...string) *hotplug {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{
		"bus/pci/devices/0000:00:05.0/driver",
		"bus/pci/devices/0000:00:05.0/virtio3/block/vdc",
		"bus/pci/devices/0000:00:06.0",
		"fs/ext4",
	} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range ext4 {
		os.Mkdir(filepath.Join(dir, "fs/ext4", name), 0o755)
	}
	return &hotplug{sys: openPath(t, dir), root: -1}
}

func TestMemberDevices(t *testing.T) {
	h := fakeSys(t)
	if !h.bound("0000:00:05.0") || h.bound("0000:00:06.0") || h.bound("") {
		t.Error("bound")
	}
	if err := h.find([]string{"0000:00:05.0"}); err != nil {
		t.Errorf("find, bound already: %v", err)
	}
	if d := h.disks("0000:00:05.0"); !slices.Equal(d, []string{"vdc"}) {
		t.Errorf("disks: %v", d)
	}
	if h.mounted([]string{"0000:00:05.0"}) {
		t.Error("mounted with nothing in fs/ext4")
	}
	// Another disk's file systems are not the member's.
	if fakeSys(t, "vda", "vdca").mounted([]string{"0000:00:05.0"}) {
		t.Error("mounted by another disk's")
	}
	if !fakeSys(t, "vda", "vdc1").mounted([]string{"0000:00:05.0"}) {
		t.Error("not mounted with a partition's")
	}
	for _, c := range []struct {
		name, disk string
		want       bool
	}{{"vdc", "vdc", true}, {"vdc12", "vdc", true}, {"vdca", "vdc", false}, {"vdb1", "vdc", false}} {
		if isPartitionOf(c.name, c.disk) != c.want {
			t.Errorf("isPartitionOf(%s, %s)", c.name, c.disk)
		}
	}
}

// A rescan waits for the devices the kernel let go of to have left the
// bus, as the host says, or for unplugWait.
func TestRescanWaitsForUnplugged(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bus/pci"), 0o755); err != nil {
		t.Fatal(err)
	}
	rescan := filepath.Join(dir, "bus/pci/rescan")
	if err := os.WriteFile(rescan, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h := &hotplug{sys: openPath(t, dir), root: -1}
	rescanned := func() bool {
		b, _ := os.ReadFile(rescan)
		return string(b) == "1"
	}

	left("0000:00:02.0")
	left("0000:00:03.0")
	go func() {
		time.Sleep(50 * time.Millisecond)
		unplugged([]string{"0000:00:02.0"})
		time.Sleep(50 * time.Millisecond)
		unplugged([]string{"0000:00:03.0"})
	}()
	start := time.Now()
	if err := h.rescan(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d >= unplugWait {
		t.Errorf("rescanned after %v, not once both had left", d)
	}
	if !rescanned() {
		t.Error("did not rescan")
	}

	// The host never says: the rescan goes ahead after unplugWait.
	defer func(w time.Duration) { unplugWait = w }(unplugWait)
	unplugWait = 100 * time.Millisecond
	os.WriteFile(rescan, nil, 0o644)
	left("0000:00:04.0")
	start = time.Now()
	if err := h.rescan(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < unplugWait {
		t.Errorf("rescanned after %v, before unplugWait", d)
	}
	leaving.Lock()
	n := len(leaving.addrs)
	leaving.Unlock()
	if n != 0 || !rescanned() {
		t.Errorf("after unplugWait: %d still leaving, rescanned %v", n, rescanned())
	}
}

func TestMemberSet(t *testing.T) {
	s := &memberSet{byIndex: map[int]*member{}}
	a, b := &member{index: 1, memory: 100}, &member{index: 2, memory: 50}
	if s.add(a) != nil || s.add(b) != nil || s.add(&member{index: 1}) == nil {
		t.Fatal("add")
	}
	if s.n.Load() != 2 || s.memory() != 150 {
		t.Errorf("n %d, memory %d", s.n.Load(), s.memory())
	}
	// Asked to end before it is forked: it is killed once it is.
	if pid, link := s.endAsked(a); pid != 0 || link != nil {
		t.Error("an unforked member has a pid")
	}
	if !s.started(a, 40, nil) || s.started(b, 41, nil) {
		t.Error("started")
	}
	if pids := s.initPids(); !pids[40] || !pids[41] || len(pids) != 2 {
		t.Errorf("init pids %v", pids)
	}
	s.remove(a)
	if s.get(1) != nil || s.n.Load() != 1 || s.memory() != 50 {
		t.Error("remove")
	}
	if all := s.close(); len(all) != 1 || all[0] != b {
		t.Errorf("close: %v", all)
	}
	if s.add(&member{index: 3}) == nil {
		t.Error("a member started after the container ended")
	}
}

func TestGrowTotal(t *testing.T) {
	defer growLimit.Store(0)
	defer func(m *memberSet) { members = m }(members)
	members = &memberSet{byIndex: map[int]*member{}}
	members.add(&member{index: 1, memory: 256 << 20})
	if growTotal() != 0 {
		t.Error("a guest that does not grow")
	}
	growLimit.Store(512 << 20)
	if growTotal() != 768<<20 {
		t.Errorf("total %d", growTotal())
	}
	if !members.setMemory(1, 128<<20) || members.setMemory(2, 1) || growTotal() != 640<<20 {
		t.Errorf("after setMemory: %d", growTotal())
	}
}

func TestRemoveCgroupAt(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "m1", "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "m1", "c"), 0o755)
	os.Mkdir(filepath.Join(dir, "m2"), 0o755)
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := removeCgroupAt(int(d.Fd()), "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "m1")); !os.IsNotExist(err) {
		t.Errorf("m1 is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "m2")); err != nil {
		t.Errorf("m2 went too: %v", err)
	}
	if err := removeCgroupAt(int(d.Fd()), "m3"); err != nil {
		t.Errorf("one already gone: %v", err)
	}
}
