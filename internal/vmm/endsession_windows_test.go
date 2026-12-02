//go:build windows

package vmm

import (
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// TestShutdown checks how a container stopped as its session ends is
// recorded: with its own exit code, not restarted, and not as stopped by
// hand, so that a daemon starts it again as its policy says.
func TestShutdown(t *testing.T) {
	shutdown := func(s *Supervisor, session *uint32) <-chan container.Reply {
		got := make(chan container.Reply, 1)
		go func() { got <- s.Shutdown(session, time.Minute) }()
		return got
	}
	recorded := func(s *Supervisor) container.State {
		t.Helper()
		c, err := s.store.Get(s.rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c.State
	}
	here := currentSession()

	// Running: no restart, whatever the policy.
	s := testSupervisor(t, "unless-stopped")
	b := s.beginBoot(testProxy(t))
	s.started(b, 1)
	got := shutdown(s, &here)
	<-s.stopCh
	if restart, _ := s.endBoot(b, 3, nil); restart {
		t.Error("restarted as the session ended")
	}
	s.finish()
	if r := <-got; !r.OK || r.Status != container.Stopped {
		t.Errorf("reply %+v", r)
	}
	if st := recorded(s); st.Status != container.Stopped || st.ManuallyStopped || !container.StartsWithDaemon(s.rec.Config, st) {
		t.Errorf("recorded %+v", st)
	}

	// Waiting to start again.
	s = testSupervisor(t, "always")
	if _, restart, _ := runBoot(t, s, 4, false); !restart {
		t.Fatal("not restarting")
	}
	got = shutdown(s, nil)
	if s.waitRestart(time.Hour) {
		t.Fatal("waited through the session's end")
	}
	s.finish()
	<-got
	if st := recorded(s); st.Status != container.Stopped || st.ManuallyStopped || st.ExitCode != 4 {
		t.Errorf("recorded, restarting: %+v", st)
	}

	// Stopped by hand first, the session's end changes nothing.
	s = testSupervisor(t, "unless-stopped")
	b = s.beginBoot(testProxy(t))
	s.started(b, 1)
	go s.stop(guestspec.SIGTERM, time.Minute)
	<-s.stopCh
	for {
		s.mu.Lock()
		killed := b.killed
		s.mu.Unlock()
		if killed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	got = shutdown(s, &here)
	s.endBoot(b, 0, nil)
	s.finish()
	<-got
	if st := recorded(s); !st.ManuallyStopped {
		t.Errorf("stopped by hand, then for the session: %+v", st)
	}

	// Another session's end is not this container's.
	s = testSupervisor(t, "always")
	b = s.beginBoot(testProxy(t))
	s.started(b, 1)
	other := here + 1
	if r := <-shutdown(s, &other); !r.OK || r.Status != container.Running || s.stopping {
		t.Errorf("another session's end: %+v", r)
	}
	s.endBoot(b, 0, nil)
}
