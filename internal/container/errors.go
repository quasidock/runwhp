package container

import (
	"errors"
	"fmt"
	"strings"
)

// Errors that say why a container refused what was asked of it. They come
// wrapped in Refuse's, which words them for people, so that callers can
// tell them apart with errors.Is: the Engine API answers each with a status
// of its own.
var (
	ErrRunning    = errors.New("container is running")
	ErrNotRunning = errors.New("container is not running")
	ErrBusy       = errors.New("container is busy")
	ErrPaused     = errors.New("container is paused")
	ErrNotPaused  = errors.New("container is not paused")
	// ErrVolumeInUse: a volume the container needs is another's, which has
	// its disk.
	ErrVolumeInUse = errors.New("volume is in use")
	// ErrHostGone: the container whose network a container shares is no
	// more. It is an ErrNotRunning too, as such a container does not start.
	ErrHostGone = fmt.Errorf("the container whose network it shares is gone: %w", ErrNotRunning)
)

type refusal struct {
	msg  string
	kind error
}

func (r *refusal) Error() string { return r.msg }
func (r *refusal) Unwrap() error { return r.kind }

// HostNotRunning refuses to start a container that shares the network of
// one, called name, that is not running but status, as Docker words it.
func HostNotRunning(name, status string) error {
	return Refuse(ErrNotRunning, "cannot join network namespace of a non running container: container %s is %s", name, status)
}

// HostGone refuses to start a container that shares the network of one,
// with the ID id, that is no more, as Docker words it.
func HostGone(id string) error {
	return Refuse(ErrHostGone, "joining network namespace of container: No such container: %s", id)
}

// Refuse returns an error that reads as format says and is kind to
// errors.Is.
func Refuse(kind error, format string, a ...any) error {
	return &refusal{msg: fmt.Sprintf(format, a...), kind: kind}
}

// ReplyError is a Reply's Error as an error, recognising the refusals a
// container's runwhp words: it returns nil for a reply that is OK.
func ReplyError(rep Reply) error {
	if rep.OK {
		return nil
	}
	msg := rep.Error
	if msg == "" {
		msg = "the container's runwhp refused, without saying why"
	}
	switch {
	case strings.Contains(msg, ErrRunning.Error()):
		return Refuse(ErrRunning, "%s", msg)
	case strings.Contains(msg, "joining network namespace of container: "):
		return Refuse(ErrHostGone, "%s", msg)
	case strings.Contains(msg, "is not running"), strings.HasSuffix(msg, ErrNotRunning.Error()),
		strings.Contains(msg, "of a non running container"):
		return Refuse(ErrNotRunning, "%s", msg)
	case strings.Contains(msg, "is already paused"):
		return Refuse(ErrPaused, "%s", msg)
	case strings.Contains(msg, "is not paused"):
		return Refuse(ErrNotPaused, "%s", msg)
	case strings.Contains(msg, "still being created"), strings.Contains(msg, "being created or stopped"):
		return Refuse(ErrBusy, "%s", msg)
	case strings.Contains(msg, ErrNetworksRunning.Error()), strings.Contains(msg, ErrResourcesRunning.Error()):
		return Refuse(ErrRunning, "%s", msg)
	case strings.HasPrefix(msg, "volume ") && strings.Contains(msg, " is in use by "):
		return Refuse(ErrVolumeInUse, "%s", msg)
	}
	return errors.New(msg)
}
