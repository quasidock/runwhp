//go:build windows

package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/emulator"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
)

// A running container's runwhp hosts members: containers made with
// --network container:NAME naming it, each of which runs in its guest
// under a member init of its own (see guest/init/memberhost_linux.go). A
// member's own runwhp asks for it with container.OpJoin and keeps the
// connection open while the member runs. This runwhp opens the member's
// storage, puts its devices on the guest's bus and asks init to start it;
// the member's runwhp then reaches its member init through this one's
// pipe, as OpConnect carries it, and closes its join connection to end it.

// MemberWait bounds how long the host waits for init to start a member,
// or to say one has ended once asked: its devices take a moment to come
// up, and its file systems to be let go of.
const MemberWait = 20 * time.Second

// memberHost is what a guest's runwhp keeps of the members in the guest.
type memberHost struct {
	send      func(guestspec.Control) bool
	listening func() bool
	logf      func(string, ...any)
	// joinMu has one member join at a time, as each puts devices on the bus.
	joinMu sync.Mutex

	mu      sync.Mutex
	members map[int]*hostedMember
	seq     uint64
	replies map[uint64]chan *guestspec.Member
	// ended is set once the guest's own container has ended, closed once
	// the guest has stopped, as reason says.
	ended  bool
	closed bool
	reason string
	gone   chan struct{}
}

// hostedMember is a member in the guest.
type hostedMember struct {
	index   int
	id      string // the member container's ID
	storage *containerStorage
	layer   *PendingLayer
	addrs   []vm.PCIAddress
	blks    []*virtio.Blk
	memory  uint64 // its memory in a guest that grows
	stop    func() // ends its services
	endOnce sync.Once
	// ended takes init's Event.Member{Ended}; left is closed once the
	// member has left the guest, with reason set if it did not end of
	// itself.
	ended  chan *guestspec.Member
	left   chan struct{}
	reason string
}

func newMemberHost(proxy *SignalProxy, logf func(string, ...any)) *memberHost {
	return &memberHost{send: proxy.queue.send, listening: proxy.listening, logf: logf,
		members: map[int]*hostedMember{}, replies: map[uint64]chan *guestspec.Member{}, gone: make(chan struct{})}
}

// deliver is eventWriter's onMember: an answer goes to whoever asked, an
// Ended init sent of itself to the member's watcher.
func (h *memberHost) deliver(m *guestspec.Member) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m.Seq != 0 {
		if ch := h.replies[m.Seq]; ch != nil {
			delete(h.replies, m.Seq)
			ch <- m
		}
		return
	}
	if hm := h.members[m.Index]; hm != nil && m.Ended {
		select {
		case hm.ended <- m:
		default:
		}
	}
}

// containerEnded is told the guest's own container has ended: its members
// end with it.
func (h *memberHost) containerEnded() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ended = true
}

// ask sends m, numbered, to init and returns its answer.
func (h *memberHost) ask(ctx context.Context, m *guestspec.Member) (*guestspec.Member, error) {
	if !h.listening() {
		return nil, ErrNotRunning
	}
	ch := make(chan *guestspec.Member, 1)
	h.mu.Lock()
	h.seq++
	m.Seq = h.seq
	h.replies[m.Seq] = ch
	h.mu.Unlock()
	forget := func() {
		h.mu.Lock()
		delete(h.replies, m.Seq)
		h.mu.Unlock()
	}
	if !h.send(guestspec.Control{Member: m}) {
		forget()
		return nil, ErrNotRunning
	}
	timer := time.NewTimer(MemberWait)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r, nil
	case <-timer.C:
		forget()
		return nil, fmt.Errorf("the guest's init did not answer within %v", MemberWait)
	case <-h.gone:
		forget()
		return nil, ErrNotRunning
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}

// reserve picks the index of a member with the ID id.
func (h *memberHost) reserve(id string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.ended {
		return 0, ErrNotRunning
	}
	for _, hm := range h.members {
		if hm != nil && hm.id == id {
			return 0, fmt.Errorf("container %s runs in the guest already", shortID(id))
		}
	}
	for k := 1; k <= guestspec.MaxMembers; k++ {
		if _, used := h.members[k]; !used {
			h.members[k] = nil // reserved
			return k, nil
		}
	}
	return 0, fmt.Errorf("the guest has %d members already", guestspec.MaxMembers)
}

// unreserve gives index k back.
func (h *memberHost) unreserve(k int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.members, k)
}

// has reports whether member k is in the guest.
func (h *memberHost) has(k int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.members[k] != nil
}

// get returns member k, or nil.
func (h *memberHost) get(k int) *hostedMember {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.members[k]
}

// memory is the memory of the members, all together.
func (h *memberHost) memory() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	var sum uint64
	for _, hm := range h.members {
		if hm != nil {
			sum += hm.memory
		}
	}
	return sum
}

func shortID(id string) string { return id[:min(len(id), 12)] }

// join runs the container rec in the guest vh, of the container named
// host, as a member, as req asks, and returns it once its init listens for
// its streams.
func (h *memberHost) join(ctx context.Context, root string, rec *container.Container, req *container.JoinRequest, vh *vmHandles, host string) (*hostedMember, error) {
	h.joinMu.Lock()
	defer h.joinMu.Unlock()
	k, err := h.reserve(rec.ID)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	hm := &hostedMember{index: k, id: rec.ID, ended: make(chan *guestspec.Member, 1), left: make(chan struct{})}
	cfg := rec.Config
	if vh.plug != nil && cfg.Memory > 0 {
		if room := vh.plug.room(); cfg.Memory > room {
			h.unreserve(k)
			return nil, fmt.Errorf("container %s's guest has room for %d MiB more, not %d MiB", host, room>>20, cfg.Memory>>20)
		}
		hm.memory = cfg.Memory
	}
	// Undone, last first, should the join fail before init has the member.
	var undo []func()
	failed := func(err error) (*hostedMember, error) {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		h.unreserve(k)
		return nil, err
	}
	// A member's layers are disks, hot-added: the guest's region of
	// persistent memory was laid out as it booted.
	storage, err := openStorage(ctx, root, cfg, false, false, vh.logf)
	if err != nil {
		return failed(err)
	}
	hm.storage = storage
	undo = append(undo, storage.close)
	hm.layer = StartLayer(rec.RW(), cfg.StorageSize, cfg.AutoRemove)
	undo = append(undo, hm.layer.Close)
	lr := hm.layer.get()
	if lr.err != nil {
		return failed(lr.err)
	}
	keep := lr.file != nil && !hm.layer.scratch
	if lr.file != nil {
		size, err := lr.file.Size()
		if err != nil {
			return failed(err)
		}
		storage.setScratch(lr.file, size, keep)
	}
	storage.renameFor(k)

	// Its -m is its cgroup's limit, in a guest that grows or not.
	spec := containerSpec(cfg, storage, lr.file != nil, keep, nil, bootHooks{waitStart: req.WaitStart}, guestOpts{}, cfg.Memory, vh.logf)
	spec.MemInfo = vh.plug != nil && memInfoView()
	spec.Member = k
	spec.Trace = req.Trace
	if spec.Emulator != nil {
		// A member's layers leave with it, and the handlers it registers
		// stay the guest's: it registers copies, of its platform's alone.
		spec.Emulator.Copy = true
		if p, err := platform.Parse(cfg.Platform); err == nil {
			spec.Emulator.Handlers = emulator.Binfmts(&p)
		}
	}
	spec.ClockSync = false // the guest's init keeps the clock
	if cfg.TTY {
		spec.Rows, spec.Cols = req.Rows, req.Cols
		if spec.Rows == 0 || spec.Cols == 0 {
			spec.Rows, spec.Cols = DetachedRows, DetachedCols
		}
	}
	// The services dial init once it listens: the member init does once
	// it is told its streams are open, soon after the join's answer.
	services := &eventWriter{}
	hm.stop, err = startServices(context.Background(), guestVsock{Vsock: vh.vsock, member: k}, &spec, storage, services, vh.logf)
	undo = append(undo, func() { hm.stop() })
	if err != nil {
		return failed(err)
	}

	// Should init fail the member, the devices the guest may hold stay on
	// its bus, unused: those it says are Present, or all if it never
	// answered.
	var held func(vm.PCIAddress) bool
	devices := storage.devices()
	if free := vh.probe.FreeSlots(); len(devices) > free {
		return failed(fmt.Errorf("container %s's guest has room for %d more devices, and this container needs %d: one each for its image, its writable layer, its bind mounts' shares and its volumes", host, free, len(devices)))
	}
	for _, d := range devices {
		a, err := vh.probe.AddDevice(d)
		if err != nil {
			return failed(fmt.Errorf("putting the container's devices on the guest's bus: %w", err))
		}
		hm.addrs = append(hm.addrs, a)
		undo = append(undo, func() {
			if held != nil && held(a) {
				vh.logf("member %d: the device at %s stays on the guest's bus, unused", k, a)
				return
			}
			if err := vh.probe.RemoveDevice(a); err != nil {
				vh.logf("member %d: removing the device at %s: %v", k, a, err)
			}
		})
		if b, ok := d.(*virtio.Blk); ok {
			hm.blks = append(hm.blks, b)
		}
	}
	h.mu.Lock()
	h.members[k] = hm
	h.mu.Unlock()
	if vh.plug != nil {
		vh.plug.setExtra(h.memory())
		undo = append(undo, func() {
			h.mu.Lock()
			h.members[k] = nil
			h.mu.Unlock()
			vh.plug.setExtra(h.memory())
		})
	}

	pci := make([]string, len(hm.addrs))
	for i, a := range hm.addrs {
		pci[i] = a.String()
	}
	reply, err := h.ask(ctx, &guestspec.Member{Index: k, Spec: &spec, PCI: pci, Memory: hm.memory})
	if err == nil && reply.Error != "" {
		err = errors.New(reply.Error)
	}
	if err != nil && reply != nil && reply.Pid != 0 {
		// Its init was forked: it ends, and is let go of, as any member.
		go h.watch(hm, vh)
		<-hm.left
		return nil, fmt.Errorf("starting the container in the guest: %w", err)
	}
	if err != nil {
		held = func(a vm.PCIAddress) bool { return reply == nil || slices.Contains(reply.Present, a.String()) }
		return failed(fmt.Errorf("starting the container in the guest: %w", err))
	}
	if services.onReady != nil {
		services.onReady()
	}
	go h.watch(hm, vh)
	vh.logf("member %d: container %s joined in %d ms, its init %d", k, shortID(rec.ID), time.Since(start).Milliseconds(), reply.Pid)
	return hm, nil
}

// end asks init to end the member; its watcher sees it leave.
func (h *memberHost) end(hm *hostedMember) {
	hm.endOnce.Do(func() {
		go func() {
			reply, err := h.ask(context.Background(), &guestspec.Member{Index: hm.index, End: true})
			if err != nil {
				h.logf("member %d: asking init to end it: %v", hm.index, err)
				return
			}
			if reply.Ended {
				// Init had no such member: it ended before.
				select {
				case hm.ended <- &guestspec.Member{Index: hm.index, Ended: true}:
				default:
				}
			}
		}()
	})
}

// watch waits for the member to end, or for the guest to stop, then lets
// go of what the member had.
func (h *memberHost) watch(hm *hostedMember, vh *vmHandles) {
	var ended *guestspec.Member
	select {
	case ended = <-hm.ended:
	case <-h.gone:
	}
	h.mu.Lock()
	reason := ""
	if h.ended || ended == nil {
		reason = h.reason
		if reason == "" {
			reason = "the container it shares a network with stopped"
		}
	}
	h.mu.Unlock()
	start := time.Now()
	if ended != nil {
		// The guest runs on: each device it let go of comes off its bus.
		for _, a := range hm.addrs {
			if slices.Contains(ended.Present, a.String()) {
				vh.logf("member %d: the device at %s stays on the guest's bus, unused", hm.index, a)
				continue
			}
			if err := vh.probe.RemoveDevice(a); err != nil {
				vh.logf("member %d: removing the device at %s: %v", hm.index, a, err)
			}
		}
	}
	hm.stop()
	hm.storage.close()
	hm.layer.Close()
	h.mu.Lock()
	delete(h.members, hm.index)
	h.mu.Unlock()
	if vh.plug != nil {
		vh.plug.setExtra(h.memory())
	}
	vh.logf("member %d: left in %d ms after its init ended", hm.index, time.Since(start).Milliseconds())
	hm.reason = reason
	close(hm.left)
}

// closeAll has every member leave as the guest has stopped, for reason,
// and waits a while for them to have let go of their storage.
func (h *memberHost) closeAll(reason string) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed, h.reason = true, reason
	var all []*hostedMember
	for _, hm := range h.members {
		if hm != nil {
			all = append(all, hm)
		}
	}
	close(h.gone)
	h.mu.Unlock()
	deadline := time.After(5 * time.Second)
	for _, hm := range all {
		select {
		case <-hm.left:
		case <-deadline:
			return
		}
	}
}

// join answers OpJoin on c: it runs the container the request names in
// this container's guest, and keeps c until the member has left.
func (s *Supervisor) join(c net.Conn, r *bufio.Reader, req container.Request) {
	reply := func(v any) {
		data, _ := json.Marshal(v)
		c.Write(append(data, '\n'))
	}
	refuse := func(err error) { reply(container.Reply{Error: err.Error()}) }
	if req.Join == nil {
		refuse(errors.New("bad request: a join carries no member"))
		return
	}
	h := s.running()
	if h == nil || h.members == nil {
		status := container.DockerStatus(s.status())
		if status == string(container.Running) {
			status = "stopping"
		}
		name := s.rec.Name
		if name == "" {
			name = s.rec.Short()
		}
		refuse(container.HostNotRunning(name, status))
		return
	}
	rec, err := s.store.Get(req.Join.Member)
	if err != nil {
		refuse(err)
		return
	}
	if id, ok := rec.Config.NetworkContainer(); !ok || id != s.rec.ID {
		refuse(fmt.Errorf("container %s does not share container %s's network", rec.Short(), s.rec.Short()))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*MemberWait)
	name := s.rec.Name
	if name == "" {
		name = s.rec.Short()
	}
	hm, err := h.members.join(ctx, s.root, rec, req.Join, h, name)
	cancel()
	if err != nil {
		refuse(err)
		return
	}
	reply(container.Reply{OK: true, Join: &container.JoinReply{Index: hm.index, DirectVolumes: hm.storage.direct, Grows: h.plug != nil}})
	// The member runs until its runwhp sends a line or closes the
	// connection, or it leaves of itself.
	closed := make(chan struct{})
	go func() {
		r.ReadBytes('\n')
		close(closed)
	}()
	select {
	case <-closed:
		h.members.end(hm)
		<-hm.left
	case <-hm.left:
	}
	reply(container.JoinEvent{Left: true, Reason: hm.reason})
}

// member answers OpMember.
func (s *Supervisor) member(req container.Request) container.Reply {
	h := s.running()
	if req.Member == nil {
		return container.Reply{Error: "bad request: a member request carries no member"}
	}
	if h == nil || h.members == nil {
		return container.Reply{Error: ErrNotRunning.Error()}
	}
	hm := h.members.get(req.Member.Index)
	if hm == nil {
		return container.Reply{Error: fmt.Sprintf("the guest has no member %d", req.Member.Index)}
	}
	if m := req.Member.Memory; m != nil && h.plug != nil {
		h.members.mu.Lock()
		hm.memory = *m
		h.members.mu.Unlock()
		h.plug.setExtra(h.members.memory())
		reply, err := h.members.ask(context.Background(), &guestspec.Member{Index: hm.index, Memory: *m})
		if err == nil && reply.Error != "" {
			err = errors.New(reply.Error)
		}
		if err != nil {
			return container.Reply{Error: err.Error()}
		}
	}
	rep := &container.MemberReply{CPUs: h.cpus}
	if h.plug != nil {
		h.members.mu.Lock()
		own := hm.memory
		h.members.mu.Unlock()
		rep.MaxMemory, rep.HostMemory = own+h.plug.room(), h.plug.hostLimit()
	}
	rep.NetRx, rep.NetTx = h.network.traffic()
	for _, b := range hm.blks {
		rep.BlockRead += b.BytesRead.Load()
		rep.BlockWrite += b.BytesWritten.Load()
	}
	return container.Reply{OK: true, Member: rep}
}
