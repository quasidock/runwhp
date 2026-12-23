//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// The guest's init hosts members as the host asks with Control.Member: it
// has the kernel find a member's devices, which the host has put on the
// PCI bus, starts a member init for it, and once that has ended, lets go
// of the devices and tells the host with Event.Member{Ended}.

const (
	// memberStartWait is how long a member init has to listen for its
	// streams once forked.
	memberStartWait = 5 * time.Second
	// memberEndWait is how long a member init has to end once asked,
	// before it is killed.
	memberEndWait = 2 * time.Second
	// membersEndWait is how long the container's end waits for its
	// members to end and let go of their devices.
	membersEndWait = memberEndWait + 3*time.Second
)

// member answers a Control.Member.
func (c *controller) member(m *guestspec.Member) {
	var reply guestspec.Member
	switch {
	case m.End:
		reply = guestspec.Member{Seq: m.Seq, Index: m.Index}
		if mb := members.get(m.Index); mb != nil {
			mb.end()
		} else {
			reply.Ended = true
		}
	case m.Spec != nil:
		reply = c.addMember(m)
	default:
		reply = guestspec.Member{Seq: m.Seq, Index: m.Index}
		if !members.setMemory(m.Index, m.Memory) {
			reply.Error = fmt.Sprintf("no member %d", m.Index)
		}
	}
	c.send(guestspec.Event{Member: &reply})
}

// addMember starts the member m asks for. Once it answers with a Pid, an
// Event.Member{Ended} follows when the member has ended; without one, the
// member's devices are let go of, but for those Present.
func (c *controller) addMember(m *guestspec.Member) guestspec.Member {
	reply := guestspec.Member{Seq: m.Seq, Index: m.Index}
	failed := func(err error) guestspec.Member {
		reply.Error = err.Error()
		logf("member %d: %v", m.Index, err)
		return reply
	}
	h := hot.Load()
	switch {
	case h == nil || h.root < 0:
		return failed(errors.New("the container is still starting"))
	case m.Index < 1 || m.Index > guestspec.MaxMembers || m.Spec.Member != m.Index:
		return failed(fmt.Errorf("bad member index %d", m.Index))
	}
	start := time.Now()
	h.mu.Lock()
	err := h.find(m.PCI)
	if err != nil {
		reply.Present = h.releaseAll(m.PCI)
	}
	h.mu.Unlock()
	if err != nil {
		return failed(err)
	}
	debugf("member %d: devices found in %d µs", m.Index, time.Since(start).Microseconds())
	line, err := json.Marshal(m.Spec)
	if err != nil {
		h.mu.Lock()
		reply.Present = h.releaseAll(m.PCI)
		h.mu.Unlock()
		return failed(err)
	}
	var memory uint64
	if l := m.Spec.Limits; l != nil {
		memory = l.Memory
	}
	mb := &member{index: m.Index, pci: m.PCI, memory: memory, ended: make(chan struct{})}
	if err := members.add(mb); err != nil {
		h.mu.Lock()
		reply.Present = h.releaseAll(m.PCI)
		h.mu.Unlock()
		return failed(err)
	}
	pid, link, done, err := forkMember(h.root)
	if err != nil {
		members.remove(mb)
		close(mb.ended)
		h.mu.Lock()
		reply.Present = h.releaseAll(m.PCI)
		h.mu.Unlock()
		return failed(err)
	}
	go c.reapMember(mb, h, link, done)
	if members.started(mb, pid, link) {
		// The container ended as it forked.
		syscall.Kill(pid, syscall.SIGKILL)
	}
	wakeGrowth()
	reply.Pid = pid
	if err := waitListening(link, append(line, '\n')); err != nil {
		// It ends, and is reaped, as any other.
		syscall.Kill(pid, syscall.SIGKILL)
		return failed(err)
	}
	debugf("member %d: member init %d listening %d µs after the request", m.Index, pid, time.Since(start).Microseconds())
	return reply
}

// forkMember starts a member init, below root, the initramfs's, and
// returns its pid, init's end of its link, and its exit status to come.
func forkMember(root int) (int, *os.File, <-chan syscall.WaitStatus, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("making the member's link: %w", err)
	}
	// Init's end does not block, so that it takes a deadline.
	unix.SetNonblock(fds[0], true)
	link := os.NewFile(uintptr(fds[0]), "member link")
	theirs := os.NewFile(uintptr(fds[1]), "member link")
	defer theirs.Close()
	null, err := openBelow(root, "dev/null", unix.O_RDWR)
	if err != nil {
		link.Close()
		return 0, nil, nil, err
	}
	defer null.Close()
	out, err := openBelow(root, "dev/console", unix.O_WRONLY)
	if err != nil {
		out = null
	} else {
		defer out.Close()
	}
	attr := &syscall.ProcAttr{
		Files: []uintptr{null.Fd(), out.Fd(), out.Fd(), theirs.Fd()},
		Sys: &syscall.SysProcAttr{
			Setsid:       true,
			Cloneflags:   syscall.CLONE_NEWPID,
			Unshareflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWUTS | syscall.CLONE_NEWIPC,
		},
	}
	pid, done, err := children.Start(func() (int, error) {
		return confinement{root: root}.forkExec("/init", []string{"/init", memberArg}, attr)
	})
	if err != nil {
		link.Close()
		return 0, nil, nil, fmt.Errorf("starting the member init: %w", err)
	}
	return pid, link, done, nil
}

// openBelow opens name below the directory dir.
func openBelow(dir int, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

// waitListening writes the member's spec, a JSON line, on its link, and
// waits for the member init to say it listens.
func waitListening(link *os.File, spec []byte) error {
	link.SetDeadline(time.Now().Add(memberStartWait))
	defer link.SetDeadline(time.Time{})
	if _, err := link.Write(spec); err != nil {
		return fmt.Errorf("handing the member init its spec: %w", err)
	}
	line, err := guestproc.ReadLine(link)
	if err != nil {
		return fmt.Errorf("the member init did not start: %w", err)
	}
	if string(line) != memberListening {
		return fmt.Errorf("the member init said %q", line)
	}
	return nil
}

// end asks the member init to end, and kills it if it has not within
// memberEndWait.
func (mb *member) end() {
	pid, link := members.endAsked(mb)
	if pid == 0 {
		return // not forked yet: addMember kills it once it is
	}
	mb.endOnce.Do(func() {
		link.SetWriteDeadline(time.Now().Add(time.Second))
		link.Write([]byte(memberEnd + "\n"))
		go func() {
			select {
			case <-mb.ended:
			case <-time.After(memberEndWait):
				logf("member %d did not end within %v: killing it", mb.index, memberEndWait)
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}()
	})
}

// reapMember waits for the member init to end, then lets go of its
// devices, once nothing of its file systems is mounted, and tells the
// host.
func (c *controller) reapMember(mb *member, h *hotplug, link *os.File, done <-chan syscall.WaitStatus) {
	ws := <-done
	start := time.Now()
	debugf("member %d: member init ended: %v", mb.index, ws)
	link.Close()
	if !poll(hotplugWait, func() bool { return !h.mounted(mb.pci) }) {
		logf("member %d: its file systems are still mounted %v after it ended", mb.index, hotplugWait)
	}
	unmounted := time.Now()
	h.mu.Lock()
	present := h.releaseAll(mb.pci)
	h.mu.Unlock()
	debugf("member %d: unmounted in %d µs, %d devices let go of in %d µs", mb.index, unmounted.Sub(start).Microseconds(), len(mb.pci), time.Since(unmounted).Microseconds())
	// A member that comes later at its index gets a cgroup of its own,
	// with neither this one's limits, freezing nor counts.
	if !poll(hotplugWait, func() bool { return pod.removeChild("m"+strconv.Itoa(mb.index)) == nil }) {
		logf("member %d: its cgroup is still there %v after it ended: %v", mb.index, hotplugWait, pod.removeChild("m"+strconv.Itoa(mb.index)))
	}
	members.remove(mb)
	wakeGrowth()
	c.send(guestspec.Event{Member: &guestspec.Member{Index: mb.index, Ended: true, Present: present}})
	close(mb.ended)
}

// endMembers ends every member, as the container ends, and waits for them
// to have let go of their devices; no member starts after.
func endMembers() {
	all := members.close()
	if len(all) == 0 {
		return
	}
	for _, mb := range all {
		mb.end()
	}
	deadline := time.After(membersEndWait)
	for _, mb := range all {
		select {
		case <-mb.ended:
		case <-deadline:
			logf("members still ending %v after the container ended", membersEndWait)
			return
		}
	}
}

// growTotal is the memory the guest's containers may use in a guest that
// grows, the container's and its members', or 0 in any other guest.
func growTotal() uint64 {
	l := growLimit.Load()
	if l == 0 {
		return 0
	}
	return l + members.memory()
}

// find has the kernel find the devices at pci, and waits for their
// drivers to have them.
func (h *hotplug) find(pci []string) error {
	bound := func() bool {
		for _, bdf := range pci {
			if !h.bound(bdf) {
				return false
			}
		}
		return true
	}
	if bound() {
		return nil
	}
	if err := h.rescan(); err != nil {
		return fmt.Errorf("the guest's kernel cannot rescan its PCI bus: %w", err)
	}
	if !poll(hotplugWait, bound) {
		var missing []string
		for _, bdf := range pci {
			if !h.bound(bdf) {
				missing = append(missing, bdf)
			}
		}
		return fmt.Errorf("the member's devices at %s did not appear", strings.Join(missing, ", "))
	}
	return nil
}

// bound reports whether a driver has the device at bdf.
func (h *hotplug) bound(bdf string) bool {
	return bdf != "" && unix.Faccessat(h.sys, path.Join("bus/pci/devices", bdf, "driver"), unix.F_OK, 0) == nil
}

// releaseAll lets go of the devices at pci, all at once, and returns those
// still there. A disk's driver waits for RCU grace periods as it goes, 15
// ms each in a guest this idle: they are expedited meanwhile.
func (h *hotplug) releaseAll(pci []string) (present []string) {
	if len(pci) == 0 {
		return nil
	}
	if storage.rcuExpedited >= 0 {
		unix.Write(storage.rcuExpedited, []byte("1"))
		defer unix.Write(storage.rcuExpedited, []byte("0"))
	}
	still := make([]bool, len(pci))
	var wg sync.WaitGroup
	for i, bdf := range pci {
		wg.Go(func() { still[i] = h.exists(bdf) && h.release(bdf) })
	}
	wg.Wait()
	for i, bdf := range pci {
		if still[i] {
			present = append(present, bdf)
		}
	}
	return present
}

// mounted reports whether an ext4 file system on a disk at pci, or on one
// of its partitions, is still mounted: the kernel lets go of a member's
// mounts a little after its last process has ended, and syncs them as it
// does.
func (h *hotplug) mounted(pci []string) bool {
	var disks []string
	for _, bdf := range pci {
		disks = append(disks, h.disks(bdf)...)
	}
	if len(disks) == 0 {
		return false
	}
	names, _ := h.list("fs/ext4")
	for _, name := range names {
		for _, d := range disks {
			if isPartitionOf(name, d) {
				return true
			}
		}
	}
	return false
}

// disks lists the block devices of the virtio device at bdf: vdb, say.
func (h *hotplug) disks(bdf string) []string {
	dir := path.Join("bus/pci/devices", bdf)
	names, _ := h.list(dir)
	var disks []string
	for _, n := range names {
		if strings.HasPrefix(n, "virtio") {
			blocks, _ := h.list(path.Join(dir, n, "block"))
			disks = append(disks, blocks...)
		}
	}
	return disks
}

// isPartitionOf reports whether name is disk, or one of its partitions:
// vdb or vdb3 for vdb, but not vdba.
func isPartitionOf(name, disk string) bool {
	rest, ok := strings.CutPrefix(name, disk)
	if !ok {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// list lists a directory of the initramfs's /sys.
func (h *hotplug) list(name string) ([]string, error) {
	fd, err := unix.Openat(h.sys, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	return f.Readdirnames(-1)
}
