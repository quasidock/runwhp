//go:build windows

package vmm

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/memplug"
)

// fakeMemberHost is a memberHost whose init answers as answer says.
func fakeMemberHost(t *testing.T, answer func(*guestspec.Member) *guestspec.Member) *memberHost {
	h := &memberHost{listening: func() bool { return true }, logf: t.Logf,
		members: map[int]*hostedMember{}, replies: map[uint64]chan *guestspec.Member{}, gone: make(chan struct{})}
	h.send = func(c guestspec.Control) bool {
		if r := answer(c.Member); r != nil {
			r.Seq = c.Member.Seq
			go h.deliver(r)
		}
		return true
	}
	return h
}

func TestMemberHostReserve(t *testing.T) {
	h := fakeMemberHost(t, nil)
	a, err := h.reserve("aaaa")
	if err != nil || a != 1 {
		t.Fatalf("first: %d %v", a, err)
	}
	h.members[a] = &hostedMember{index: a, id: "aaaa"}
	if _, err := h.reserve("aaaa"); err == nil {
		t.Error("the same container twice")
	}
	b, _ := h.reserve("bbbb")
	if b != 2 || h.has(b) {
		t.Errorf("second: %d, has %v", b, h.has(b))
	}
	h.unreserve(a)
	if c, _ := h.reserve("cccc"); c != 1 {
		t.Errorf("a freed index is taken again: %d", c)
	}
	h.containerEnded()
	if _, err := h.reserve("dddd"); err == nil {
		t.Error("a member joined after the container ended")
	}
}

func TestMemberHostAsk(t *testing.T) {
	h := fakeMemberHost(t, func(m *guestspec.Member) *guestspec.Member {
		return &guestspec.Member{Index: m.Index, Pid: 40 + m.Index}
	})
	r, err := h.ask(context.Background(), &guestspec.Member{Index: 3})
	if err != nil || r.Pid != 43 || len(h.replies) != 0 {
		t.Fatalf("%+v %v, %d waiting", r, err, len(h.replies))
	}
	// An Ended init sends of itself reaches the member's watcher, not an
	// asker.
	hm := &hostedMember{index: 3, ended: make(chan *guestspec.Member, 1)}
	h.members[3] = hm
	h.deliver(&guestspec.Member{Index: 3, Ended: true, Present: []string{"0000:00:09.0"}})
	select {
	case m := <-hm.ended:
		if len(m.Present) != 1 {
			t.Errorf("ended %+v", m)
		}
	default:
		t.Error("Ended not delivered")
	}
	// No answer: ask gives up as the guest stops.
	silent := fakeMemberHost(t, func(*guestspec.Member) *guestspec.Member { return nil })
	go func() {
		time.Sleep(20 * time.Millisecond)
		silent.closeAll("stopped")
	}()
	if _, err := silent.ask(context.Background(), &guestspec.Member{Index: 1}); err != ErrNotRunning {
		t.Errorf("ask as the guest stops: %v", err)
	}
}

func TestMemberHostEnd(t *testing.T) {
	// Init no longer has the member: end sees it ended.
	h := fakeMemberHost(t, func(m *guestspec.Member) *guestspec.Member {
		return &guestspec.Member{Index: m.Index, Ended: m.End}
	})
	hm := &hostedMember{index: 2, ended: make(chan *guestspec.Member, 1)}
	h.members[2] = hm
	h.end(hm)
	h.end(hm) // once
	select {
	case <-hm.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("not ended")
	}
}

func TestMemPlugExtra(t *testing.T) {
	m := newMemPlug(hotplug{base: 256 << 20, addr: 1 << 32, size: 4 << 30}, 512<<20, t.Logf)
	max := m.maxLimit()
	m.setExtra(1 << 30)
	if m.maxLimit() != max-1<<30 {
		t.Errorf("max %d, want %d", m.maxLimit(), max-1<<30)
	}
	if room := m.room(); room != m.base+m.dev.RegionSize()-512<<20-1<<30 {
		t.Errorf("room %d", room)
	}
	if m.policy.Cap != memplug.CapFor(512<<20+1<<30) {
		t.Errorf("cap %d", m.policy.Cap)
	}
	m.setLimit(256 << 20)
	if m.policy.Cap != memplug.CapFor(256<<20+1<<30) {
		t.Errorf("cap after setLimit %d", m.policy.Cap)
	}
}

func TestHostDown(t *testing.T) {
	down := hostDown{container.HostNotRunning("r44a", container.DockerStatus(container.Stopped))}
	if down.Error() != "cannot join network namespace of a non running container: container r44a is exited" {
		t.Errorf("%q", down.Error())
	}
	wrapped := fmt.Errorf("starting: %w", down)
	if !isHostDown(wrapped) || !heldElsewhere(wrapped) || !errors.Is(wrapped, container.ErrNotRunning) {
		t.Error("a host that does not run: not held elsewhere")
	}
	if isHostDown(container.ErrNotRunning) || heldElsewhere(errors.New("other")) {
		t.Error("another error: held elsewhere")
	}
	// Without a store, or a record, the host is gone, as Docker words it.
	if err := hostState(nil, "abc"); err.Error() != "joining network namespace of container: No such container: abc" {
		t.Errorf("%v", err)
	}
}
