package buildcache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// lockPoll is how often a wait for a cache mount's volume asks again.
const lockPoll = 50 * time.Millisecond

// lockPath is the file whose lock a cache mount's volume is held by. It is
// never removed, so that two builds cannot hold locks on two files of one
// name.
func (s *Store) lockPath(name string) string { return filepath.Join(s.dir, "locks", name) }

// TryLockVolume takes the cache mount volume name for the caller, or
// reports false if another build, of this process or another, has it. The
// volume need not exist. Windows lets go of the lock when the process ends,
// however it ends.
func (s *Store) TryLockVolume(name string) (release func(), ok bool, err error) {
	path := s.lockPath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	err = windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		windows.CloseHandle(h)
		return nil, false, nil
	}
	if err != nil {
		windows.CloseHandle(h)
		return nil, false, &os.PathError{Op: "lock", Path: path, Err: err}
	}
	return func() {
		windows.UnlockFileEx(h, 0, 1, 0, new(windows.Overlapped))
		windows.CloseHandle(h)
	}, true, nil
}

// LockVolume is TryLockVolume, but waits for the volume until ctx ends,
// calling waiting once, if it is not nil, when it has to.
func (s *Store) LockVolume(ctx context.Context, name string, waiting func()) (release func(), err error) {
	for first := true; ; first = false {
		release, ok, err := s.TryLockVolume(name)
		if err != nil || ok {
			return release, err
		}
		if first && waiting != nil {
			waiting()
		}
		select {
		case <-time.After(lockPoll):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
