package vmm

import (
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volume"
)

// testSupervisor runs no VM: boots are begun and ended by the test, which
// stands in for bootContainer.
func testSupervisor(t *testing.T, policy string) *Supervisor {
	t.Helper()
	root := t.TempDir()
	store := container.Open(root)
	p, err := container.ParseRestartPolicy(policy)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &container.Config{Version: container.ConfigVersion, ID: container.NewID(), Created: time.Now().UTC(),
		Image: "alpine:3.20", Args: []string{"true"}, Restart: p}
	rec, err := store.Create(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Supervise(root, store, rec, container.OutputLog)
	if err != nil {
		t.Fatal(err)
	}
	s.policy = p
	s.backoff = container.Backoff{Initial: 10 * time.Millisecond, Max: 40 * time.Millisecond}
	t.Cleanup(func() {
		select {
		case <-s.done:
		default:
			s.finish()
		}
	})
	return s
}

func testProxy(t *testing.T) *SignalProxy {
	return &SignalProxy{stop: func() {}, queue: newControlQueue(), logf: t.Logf}
}

// runBoot begins a boot, starts its process unless notStarted, and ends it
// with code.
func runBoot(t *testing.T, s *Supervisor, code int, notStarted bool) (*vmBoot, bool, time.Duration) {
	t.Helper()
	b := s.beginBoot(testProxy(t))
	if b == nil {
		t.Fatal("no boot")
	}
	if !notStarted {
		s.started(b, 1)
	}
	restart, delay := s.endBoot(b, code, nil)
	return b, restart, delay
}

func TestRestartDecisions(t *testing.T) {
	s := testSupervisor(t, "on-failure:2")
	for i, want := range []bool{true, true, false} {
		_, restart, delay := runBoot(t, s, 3, false)
		if restart != want {
			t.Fatalf("run %d: restart %v", i+1, restart)
		}
		st := s.reply()
		if want {
			if st.Status != container.Restarting || delay != 10*time.Millisecond<<i || s.state.RestartCount != i+1 {
				t.Errorf("run %d: %+v, delay %v, count %d", i+1, st, delay, s.state.RestartCount)
			}
			if !s.waitRestart(delay) {
				t.Fatal("waitRestart")
			}
		} else if st.Status != container.Stopped || st.ExitCode != 3 {
			t.Errorf("last: %+v", st)
		} else if s.state.ManuallyStopped {
			t.Error("an exit is recorded as by hand")
		}
	}
	// The record says so.
	c, err := s.store.Get(s.rec.ID)
	if err != nil || c.State.Status != container.Stopped || c.State.RestartCount != 2 || c.State.ExitCode != 3 {
		t.Errorf("recorded %+v, %v", c.State, err)
	}

	s = testSupervisor(t, "on-failure")
	if _, restart, _ := runBoot(t, s, 0, false); restart {
		t.Error("on-failure restarted after exit 0")
	}
	s = testSupervisor(t, "always")
	if _, restart, _ := runBoot(t, s, 1, true); restart {
		t.Error("restarted a container whose process never started")
	}
	s = testSupervisor(t, "no")
	if _, restart, _ := runBoot(t, s, 1, false); restart {
		t.Error("restarted with no policy")
	}
}

// TestRestartByHand checks that a container stopped or killed, or whose
// foreground runwhp was sent a signal, is not started again.
func TestRestartByHand(t *testing.T) {
	// kill: init is not listening, so the VM is stopped at once.
	s := testSupervisor(t, "always")
	b := s.beginBoot(testProxy(t))
	s.started(b, 1)
	if err := s.Kill(1, false); err != nil {
		t.Fatal(err)
	}
	if restart, _ := s.endBoot(b, 0, nil); restart {
		t.Error("restarted after a kill")
	}
	if !s.state.ManuallyStopped {
		t.Error("a kill is not recorded as by hand")
	}

	s = testSupervisor(t, "always")
	p := testProxy(t)
	b = s.beginBoot(p)
	s.started(b, 1)
	p.signaled.Store(true)
	if restart, _ := s.endBoot(b, 130, nil); restart {
		t.Error("restarted after a signal to its runwhp")
	}
	if !s.state.ManuallyStopped {
		t.Error("a signal is not recorded as by hand")
	}

	// stop between boots ends the restarts, keeping the last exit.
	s = testSupervisor(t, "always")
	_, restart, _ := runBoot(t, s, 4, false)
	if !restart {
		t.Fatal("not restarting")
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		if err := s.Kill(guestspec.SIGTERM, false); err != nil {
			t.Error(err)
		}
	}()
	start := time.Now()
	if s.waitRestart(time.Hour) {
		t.Fatal("waited through a stop")
	}
	if time.Since(start) > 5*time.Second {
		t.Error("slow to stop")
	}
	if st := s.reply(); st.Status != container.Stopped || st.ExitCode != 4 {
		t.Errorf("after stop: %+v", st)
	}
	if c, err := s.store.Get(s.rec.ID); err != nil || !c.State.ManuallyStopped {
		t.Errorf("a stop while restarting is not recorded as by hand: %+v, %v", c.State, err)
	}
	if s.beginBoot(testProxy(t)) != nil {
		t.Error("booted after a stop")
	}
}

// TestRestartWait checks that wait on a container waiting to start again
// answers with its next run's exit, and start leaves it as it is.
func TestRestartWait(t *testing.T) {
	s := testSupervisor(t, "always")
	runBoot(t, s, 1, false)
	if r := s.Start(); !r.OK || r.Status != container.Restarting {
		t.Errorf("start while restarting: %+v", r)
	}
	got := make(chan container.Reply, 1)
	go func() { got <- s.Wait() }()
	time.Sleep(20 * time.Millisecond)
	select {
	case r := <-got:
		t.Fatalf("wait answered before the next run: %+v", r)
	default:
	}
	b := s.beginBoot(testProxy(t))
	s.started(b, 1)
	s.mu.Lock()
	s.stopRestarts()
	s.mu.Unlock()
	s.endBoot(b, 5, nil)
	select {
	case r := <-got:
		if r.ExitCode != 5 || r.Status != container.Stopped {
			t.Errorf("wait: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not answer")
	}
}

// testFreezer answers each freeze or thaw at once, or with fail.
func testFreezer(fail string) *guestFreezer {
	g := &guestFreezer{listening: func() bool { return true }, replies: make(chan *guestspec.Freeze, 1)}
	g.send = func(c guestspec.Control) bool {
		go g.deliver(&guestspec.Freeze{Seq: c.Freeze.Seq, Frozen: c.Freeze.Frozen, Error: fail})
		return true
	}
	return g
}

func TestPause(t *testing.T) {
	s := testSupervisor(t, "")
	id := s.rec.ID
	if r := s.Pause(); r.OK || r.Error != "container "+id+" is not running" {
		t.Errorf("pause before a boot: %+v", r)
	}
	b := s.beginBoot(testProxy(t))
	s.mu.Lock()
	b.vm = &vmHandles{freezer: testFreezer("")}
	s.mu.Unlock()
	s.started(b, 1)
	if r := s.Unpause(); r.OK || r.Error != "Container "+id+" is not paused" {
		t.Errorf("unpause of a running container: %+v", r)
	}
	if r := s.Pause(); !r.OK {
		t.Fatalf("pause: %+v", r)
	}
	if !s.state.Paused {
		t.Error("not recorded as paused")
	}
	s.pending.Wait()
	s.persist()
	c, err := s.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if !c.State.Paused || c.State.Status != container.Running {
		t.Errorf("recorded state: %+v", c.State)
	}
	if r := s.Pause(); r.OK || r.Error != "container "+id+" is already paused" {
		t.Errorf("second pause: %+v", r)
	}
	if r := s.Unpause(); !r.OK || s.state.Paused {
		t.Errorf("unpause: %+v, paused %v", r, s.state.Paused)
	}

	// A signal thaws it.
	s.Pause()
	s.thawAfterSignal(b)
	if s.state.Paused {
		t.Error("still paused after a signal")
	}

	// A failed freeze leaves it as it was.
	s.mu.Lock()
	b.vm = &vmHandles{freezer: testFreezer("no cgroup")}
	s.mu.Unlock()
	if r := s.Pause(); r.OK || r.Error != "pausing container "+id+": no cgroup" || s.state.Paused {
		t.Errorf("failed pause: %+v, paused %v", r, s.state.Paused)
	}

	// The boot's end clears it.
	s.mu.Lock()
	b.vm = &vmHandles{freezer: testFreezer("")}
	s.mu.Unlock()
	s.Pause()
	s.endBoot(b, 0, nil)
	if s.state.Paused {
		t.Error("paused after the boot ended")
	}
}

// TestStartClearsByHand checks that a container stopped by hand is no
// longer so once it is started again, as Docker's start clears it.
func TestStartClearsByHand(t *testing.T) {
	s := testSupervisor(t, "unless-stopped")
	b := s.beginBoot(testProxy(t))
	s.started(b, 1)
	s.Kill(guestspec.SIGKILL, false)
	s.endBoot(b, 137, nil)
	s.finish()
	rec, err := s.store.Get(s.rec.ID)
	if err != nil || !rec.State.ManuallyStopped {
		t.Fatalf("after a kill: %+v, %v", rec.State, err)
	}
	if container.StartsWithDaemon(rec.Config, rec.State) {
		t.Error("unless-stopped, killed, would start with the daemon")
	}
	again, err := Supervise(s.root, s.store, rec, container.OutputLog)
	if err != nil {
		t.Fatal(err)
	}
	defer again.finish()
	if again.state.ManuallyStopped {
		t.Error("starting again keeps the stop by hand")
	}
}

// TestFinishRemovedAlready ends a --rm container that a runwhp listing the
// containers removed as soon as its lock was given up: the anonymous volumes
// go all the same.
func TestFinishRemovedAlready(t *testing.T) {
	s := testSupervisor(t, "no")
	s.rec.Config.AutoRemove = true
	s.rec.Config.Volumes = []container.Volume{{Name: "anon", Anonymous: true}}
	vs := volume.Open(s.root)
	if _, err := vs.Create("anon", 64<<20); err != nil {
		t.Fatal(err)
	}
	for _, f := range s.files {
		f.Close()
	}
	s.lock.Close()
	if err := s.store.Remove(s.rec); err != nil {
		t.Fatal(err)
	}
	s.finish()
	if left, err := vs.List(); err != nil || len(left) != 0 {
		t.Errorf("volumes left: %+v, %v", left, err)
	}
}

// TestUpdate checks that a new restart policy decides how the run under
// way ends, and is recorded.
func TestUpdate(t *testing.T) {
	s := testSupervisor(t, "no")
	b := s.beginBoot(testProxy(t))
	s.started(b, 1)
	if r := s.Update(container.RestartPolicy{Name: container.RestartOnFailure}); !r.OK {
		t.Fatalf("update: %+v", r)
	}
	if restart, _ := s.endBoot(b, 1, nil); !restart {
		t.Error("the new policy did not restart it")
	}
	if c, err := s.store.Get(s.rec.ID); err != nil || c.Config.Restart.Name != container.RestartOnFailure {
		t.Errorf("recorded %+v, %v", c.Config.Restart, err)
	}
	// While it waits to start again, no policy ends that.
	if r := s.Update(container.RestartPolicy{}); !r.OK || r.Status != container.Restarting {
		t.Fatalf("update while restarting: %+v", r)
	}
	b = s.beginBoot(testProxy(t))
	s.started(b, 1)
	if restart, _ := s.endBoot(b, 1, nil); restart {
		t.Error("restarted with no policy")
	}

	s = testSupervisor(t, "no")
	s.rec.Config.AutoRemove = true
	if r := s.Update(container.RestartPolicy{Name: container.RestartAlways}); r.OK {
		t.Error("gave a --rm container a policy")
	}
}

// testLimiter answers each change of limits at once, or with fail, and
// keeps the last one it took.
func testLimiter(fail string, last *guestspec.Limits) *guestLimiter {
	g := &guestLimiter{listening: func() bool { return true }, replies: make(chan *guestspec.NewLimits, 1)}
	g.send = func(c guestspec.Control) bool {
		if fail == "" {
			*last = c.Limits.Limits
		}
		go g.deliver(&guestspec.NewLimits{Seq: c.Limits.Seq, Error: fail})
		return true
	}
	return g
}

func TestUpdateResources(t *testing.T) {
	s := testSupervisor(t, "no")
	s.rec.Config.CPUs, s.rec.Config.Memory = 4, 512<<20
	b := s.beginBoot(testProxy(t))
	if r := s.UpdateResources(container.Resources{PidsLimit: 5}); r.OK {
		t.Error("updated a container being created")
	}
	var last guestspec.Limits
	s.mu.Lock()
	b.vm = &vmHandles{limiter: testLimiter("", &last), cpus: 4}
	s.mu.Unlock()
	s.started(b, 1)
	recorded := func() *container.Config {
		t.Helper()
		c, err := s.store.Get(s.rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c.Config
	}
	if r := s.UpdateResources(container.Resources{NanoCPUs: 15e8, PidsLimit: 5}); !r.OK || r.Status != container.Running {
		t.Fatalf("update: %+v", r)
	}
	if want := (guestspec.Limits{NanoCPUs: 15e8, PidsLimit: 5}); last != want {
		t.Errorf("init got %+v, want %+v", last, want)
	}
	if c := recorded(); c.CPUs != 2 || c.NanoCPUs != 15e8 || c.PidsLimit != 5 {
		t.Errorf("recorded %+v", c)
	}
	// The VM has 4 vCPUs still, so 2 whole ones take a quota, and 4 none.
	if r := s.UpdateResources(container.Resources{NanoCPUs: 2e9}); !r.OK || last.NanoCPUs != 2e9 {
		t.Errorf("2 CPUs: %+v, %+v", r, last)
	}
	if r := s.UpdateResources(container.Resources{NanoCPUs: 4e9, PidsLimit: -1}); !r.OK || last != (guestspec.Limits{}) {
		t.Errorf("4 CPUs: %+v, %+v", r, last)
	}

	// A refusal changes nothing, and so does init's.
	before := recorded()
	for _, r := range []container.Resources{{NanoCPUs: 5e9, PidsLimit: 9}, {Memory: 1 << 30, PidsLimit: 9}} {
		if rep := s.UpdateResources(r); rep.OK || !strings.Contains(rep.Error, "stop the container first") {
			t.Errorf("%+v: %+v", r, rep)
		}
	}
	s.mu.Lock()
	b.vm = &vmHandles{limiter: testLimiter("no pids controller", nil), cpus: 4}
	s.mu.Unlock()
	if rep := s.UpdateResources(container.Resources{PidsLimit: 9}); rep.OK || !strings.Contains(rep.Error, "no pids controller") {
		t.Errorf("init refusing: %+v", rep)
	}
	if c := recorded(); c.PidsLimit != before.PidsLimit || c.Memory != before.Memory || c.CPUs != before.CPUs {
		t.Errorf("recorded %+v, want %+v", c, before)
	}
}
