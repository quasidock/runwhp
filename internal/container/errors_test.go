package container

import (
	"errors"
	"testing"
)

func TestReplyError(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		kind error
	}{
		{"container is not running", ErrNotRunning},
		{"container 0123 is not running", ErrNotRunning},
		{"container 0123 is already paused", ErrPaused},
		{"Container 0123 is not paused", ErrNotPaused},
		{"the container is still being created", ErrBusy},
		{"the container is being created or stopped; try again", ErrBusy},
		{"container is running", ErrRunning},
		{ErrNetworksRunning.Error(), ErrRunning},
		{"the container has 512 MiB of memory, and " + ErrResourcesRunning.Error(), ErrRunning},
		{"volume data is in use by another container", ErrVolumeInUse},
		{"volume data is in use by container web: restart it, then try again", ErrVolumeInUse},
		{"the image has no command", nil},
		{HostNotRunning("web", "exited").Error(), ErrNotRunning},
		{HostGone("0123").Error(), ErrNotRunning},
	} {
		err := ReplyError(Reply{Error: tc.msg})
		if err == nil || err.Error() != tc.msg {
			t.Errorf("%q: got %v, want the same words", tc.msg, err)
			continue
		}
		for _, k := range []error{ErrNotRunning, ErrPaused, ErrNotPaused, ErrBusy, ErrRunning, ErrVolumeInUse} {
			if got := errors.Is(err, k); got != (k == tc.kind) {
				t.Errorf("%q: errors.Is(%v) = %v", tc.msg, k, got)
			}
		}
	}
	if err := ReplyError(Reply{OK: true}); err != nil {
		t.Errorf("an OK reply gave %v", err)
	}
	if err := ReplyError(Reply{}); err == nil {
		t.Error("a refusal without words gave no error")
	}
}

func TestRefuseWording(t *testing.T) {
	err := Refuse(ErrBusy, "container %s is busy: %s", "abc", "a cp holds it")
	if err.Error() != "container abc is busy: a cp holds it" || !errors.Is(err, ErrBusy) {
		t.Fatalf("got %q", err)
	}
	// Docker 29's words for a container joining one that does not run.
	if err := HostNotRunning("r44a", "exited"); err.Error() != "cannot join network namespace of a non running container: container r44a is exited" || !errors.Is(err, ErrNotRunning) {
		t.Errorf("got %q", err)
	}
	if err := HostGone("f93d"); err.Error() != "joining network namespace of container: No such container: f93d" {
		t.Errorf("got %q", err)
	}
}

func TestDockerStatus(t *testing.T) {
	for s, want := range map[Status]string{Stopped: "exited", Creating: "created", Created: "created", Running: "running", Restarting: "restarting"} {
		if got := DockerStatus(s); got != want {
			t.Errorf("%s: %s", s, got)
		}
	}
}
