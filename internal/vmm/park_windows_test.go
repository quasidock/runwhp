//go:build windows

package vmm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/volume"
	"golang.org/x/sys/windows"
)

// parkedSupervisor is a supervisor whose container, being created, is parked
// for want of a volume. What RunBackground does with the boots that follow,
// next stands in for: it is given each, to park or to make ready; and ended,
// which gets the exit code, says the container's end was reached.
func parkedSupervisor(t *testing.T, next func(s *Supervisor, b *vmBoot)) (s *Supervisor, ended <-chan int) {
	t.Helper()
	s = testSupervisor(t, "no")
	boot := func() (*vmBoot, context.Context) {
		ctx, cancel := context.WithCancel(context.Background())
		b := s.beginBoot(&SignalProxy{stop: cancel, queue: newControlQueue(), logf: t.Logf})
		return b, ctx
	}
	b, ctx := boot()
	if !s.park(b, fmt.Errorf("booting: %w", &volume.InUseError{Name: "data", Holder: "db"})) {
		t.Fatal("not parked")
	}
	if c, err := s.store.Get(s.rec.ID); err != nil || c.State.Status != container.Created || !c.State.Active() {
		t.Fatalf("recorded %+v, %v", c.State, err)
	}
	end := make(chan int, 1)
	go func() {
		for {
			<-ctx.Done()
			if !s.reprepared(b) {
				s.endBoot(b, 128+b.parkSignal, nil)
				end <- s.reply().ExitCode
				return
			}
			if b, ctx = boot(); b == nil {
				end <- -1
				return
			}
			next(s, b)
		}
	}()
	return s, end
}

func stillHeld(s *Supervisor, b *vmBoot) {
	s.park(b, &volume.InUseError{Name: "data", Holder: "db", Hint: "restart it"})
}

// TestParkStart starts a parked container, with what it waits for still
// another's, and then free.
func TestParkStart(t *testing.T) {
	free := false
	s, _ := parkedSupervisor(t, func(s *Supervisor, b *vmBoot) {
		if !free {
			stillHeld(s, b)
			return
		}
		s.isReady(b)
	})
	b := s.current()
	rep := s.Start()
	if rep.OK || rep.Error != "volume data is in use by container db: restart it" {
		t.Errorf("start, still held: %+v", rep)
	}
	if !b.toStart {
		t.Error("the boot for a start is not known as one")
	}
	if st := s.status(); st != container.Created {
		t.Errorf("after a start that failed: %s", st)
	}
	// As Docker's daemon records a start that failed.
	if c, err := s.store.Get(s.rec.ID); err != nil || c.State.ExitCode != 128 || c.State.Error != "volume data is in use by container db: restart it" {
		t.Errorf("recorded after a start that failed: %+v, %v", c.State, err)
	}
	if b := s.current(); b.toStart {
		t.Error("a later boot counts as the start's")
	}
	free = true
	go func() {
		for s.current().parked != nil || s.status() != container.Created {
			time.Sleep(time.Millisecond)
		}
		s.started(s.current(), 7)
	}()
	if rep := s.Start(); !rep.OK || rep.Status != container.Running {
		t.Errorf("start, free: %+v", rep)
	}
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	if st.ExitCode != 0 || st.Error != "" {
		t.Errorf("running, it keeps the failed start's exit code or error: %+v", st)
	}
}

// TestHostDownEnds ends the boots of a member whose host does not run, as
// Docker's daemon ends a start that failed: one that ran before keeps how it
// last ended, and one that never ran gets 128; both get why.
func TestHostDownEnds(t *testing.T) {
	down := hostDown{container.HostNotRunning("web", "exited")}
	for _, c := range []struct {
		name     string
		code     int
		finished time.Time
		want     int
	}{
		{"ran before", 137, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 137},
		{"never ran", 0, time.Time{}, 128},
	} {
		s := testSupervisor(t, "no")
		s.state.ExitCode, s.state.FinishedAt = c.code, c.finished
		b := s.beginBoot(&SignalProxy{stop: func() {}, queue: newControlQueue(), logf: t.Logf})
		if restart, _ := s.endBoot(b, 125, down); restart {
			t.Errorf("%s: restarted", c.name)
		}
		s.mu.Lock()
		st := s.state
		s.mu.Unlock()
		if st.ExitCode != c.want || st.Error != down.Error() || st.Status != container.Stopped {
			t.Errorf("%s: %+v, want exit %d and %q", c.name, st, c.want, down.Error())
		}
		if !c.finished.IsZero() && !st.FinishedAt.Equal(c.finished) {
			t.Errorf("%s: finished at %v, want %v as before", c.name, st.FinishedAt, c.finished)
		}
	}
}

// TestParkFiles reaches for a parked container's files.
func TestParkFiles(t *testing.T) {
	s, _ := parkedSupervisor(t, stillHeld)
	b := s.current()
	if _, err := s.DialGuest(context.Background(), 1026); err == nil || !strings.Contains(err.Error(), "in use by container db") {
		t.Errorf("the files of a parked container: %v", err)
	}
	if b.toStart {
		t.Error("a boot for the files counts as a start's")
	}
}

// TestParkEnds kills and stops parked containers, which end as init would
// have ended them.
func TestParkEnds(t *testing.T) {
	s, ended := parkedSupervisor(t, stillHeld)
	if err := s.Kill(10, false); err != nil {
		t.Fatal(err)
	}
	if code := <-ended; code != 138 {
		t.Errorf("killed: exit %d", code)
	}
	if st := s.State(); st.Status != container.Stopped || st.Error != "" || !st.ManuallyStopped {
		t.Errorf("killed: %+v", st)
	}

	s, ended = parkedSupervisor(t, stillHeld)
	go s.stop(0, time.Second)
	if code := <-ended; code != 143 {
		t.Errorf("stopped: exit %d", code)
	}
	s.finish()
	if rep := s.Wait(); rep.ExitCode != 143 {
		t.Errorf("wait: %+v", rep)
	}
}

// TestParkNetworks changes a parked container's networks: the next boot takes
// them, and none is needed now.
func TestParkNetworks(t *testing.T) {
	boots := 0
	s, _ := parkedSupervisor(t, func(s *Supervisor, b *vmBoot) { boots++; stillHeld(s, b) })
	cfg := *s.rec.Config
	cfg.Network, cfg.Networks = true, []container.Attachment{{Network: strings.Repeat("cd", 32), Name: "first"}}
	s.rec.Config = &cfg
	rep := s.Networks(container.Request{Connect: &container.Attachment{Network: strings.Repeat("ab", 32), Name: "net"}})
	if !rep.OK || boots != 0 || len(s.rec.Config.Networks) != 2 {
		t.Errorf("connect: %+v, %d boots, networks %+v", rep, boots, s.rec.Config.Networks)
	}
}

// TestParkAttached checks that a runwhp attached to a parked container gets
// the output, and the exit code, of the boot that runs.
func TestParkAttached(t *testing.T) {
	s, _ := parkedSupervisor(t, func(s *Supervisor, b *vmBoot) { s.isReady(b) })
	_, r, _ := attachTest(t, s)
	go func() {
		for s.current().parked != nil || s.status() != container.Created {
			time.Sleep(time.Millisecond)
		}
		b := s.current()
		s.started(b, 7)
		s.hub.wrap(container.Stdout, nil).Write([]byte("hello"))
		s.endBoot(b, 4, nil)
	}()
	s.Start()
	kind, p, err := container.ReadFrame(r)
	if err != nil || kind != container.AttachStdout || string(p) != "hello" {
		t.Errorf("first came frame %d %q, %v", kind, p, err)
	}
	var rep container.Reply
	if kind, p, err = container.ReadFrame(r); err != nil || kind != container.AttachExit || json.Unmarshal(p, &rep) != nil || rep.ExitCode != 4 {
		t.Errorf("then frame %d %q, %v", kind, p, err)
	}
}

// TestParkRefused checks what does not park a container.
func TestParkRefused(t *testing.T) {
	held := &volume.InUseError{Name: "data"}
	for name, c := range map[string]struct {
		err    error
		change func(s *Supervisor, b *vmBoot)
		want   bool
	}{
		"a volume":                  {held, nil, true},
		"a port":                    {fmt.Errorf("publishing: %w", os.NewSyscallError("bind", windows.WSAEADDRINUSE)), nil, true},
		"an address":                {fmt.Errorf("address 1 on network x: %w", network.ErrInUse), nil, true},
		"another error":             {errors.New("no kernel"), nil, false},
		"none":                      {nil, nil, false},
		"one killed":                {held, func(s *Supervisor, b *vmBoot) { b.killed = true }, false},
		"one stopped":               {held, func(s *Supervisor, b *vmBoot) { s.stopping = true }, false},
		"a container that ran once": {held, func(s *Supervisor, b *vmBoot) { s.state.FinishedAt = time.Now() }, false},
	} {
		s := testSupervisor(t, "no")
		b := s.beginBoot(testProxy(t))
		if c.change != nil {
			c.change(s, b)
		}
		if got := s.park(b, c.err); got != c.want {
			t.Errorf("%s: parked %v", name, got)
		}
		s.endBoot(b, 0, nil)
	}
}
