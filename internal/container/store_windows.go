//go:build windows

package container

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/storefile"
	"github.com/quasidock/runwhp/internal/volume"
)

var (
	ErrNotFound  = errors.New("no such container")
	ErrAmbiguous = errors.New("more than one container matches")
	ErrNameInUse = errors.New("name is already in use")
)

// creatingGrace is how long a record may say it is being created without
// its runwhp holding its lock: the time between making the record and
// locking it, or else a runwhp that died meanwhile. One that names a runwhp
// that has ended needs none: a container that has just started says so for
// some milliseconds yet, as that is recorded in the background.
const creatingGrace = time.Minute

// removeRetry is how long Remove tries to move a container aside while
// something other than a running runwhp holds one of its files.
const removeRetry = 3 * time.Second

// Waits for a container's lock: a moment, for a process that holds it to
// look at the container or record how it ended; and longer once the runwhp
// that held it has ended. Windows signals a killed process's end before it
// has closed all its handles, and a scanner may open the lock as it
// closes: a list right after a kill found the lock held, took the
// container for running, and left a --rm container behind.
const (
	lockMoment = 200 * time.Millisecond
	lockGone   = 2 * time.Second
)

// Store is the containers in one runwhp store:
//
//	containers\<id>\config.json   Config
//	containers\<id>\state.json    State
//	containers\<id>\name          the container's name, if it has one
//	containers\<id>\lock          held, exclusively, by the runwhp running it
//	containers\<id>\rw.ext4       the writable layer
//	names\<name>                  the ID of the container called name
type Store struct {
	root string
}

func Open(root string) *Store { return &Store{root: root} }

// Root is the store's root, as Open was given it.
func (s *Store) Root() string { return s.root }

// Container is one container's record, as read from the store.
type Container struct {
	ID     string
	Name   string // empty when it has none
	Config *Config
	State  State

	dir string
}

// Short is the ID's first 12 hex digits, as Docker shows them.
func (c *Container) Short() string { return c.ID[:12] }

// Dir is the container's directory in the store.
func (c *Container) Dir() string { return c.dir }

// RW is the path of the container's writable layer: rw.ext4 in its
// directory, unless its configuration puts it elsewhere, where removing the
// container leaves it.
func (c *Container) RW() string {
	if c.Config != nil && c.Config.RWPath != "" {
		return c.Config.RWPath
	}
	return filepath.Join(c.dir, "rw.ext4")
}

// LogPath is the path of the container's log, the file being written; the
// files rotated away from it are beside it, as log.1 and so on.
func (c *Container) LogPath() string { return filepath.Join(c.dir, "log") }

// DiagLogPath is the path of runwhp's own messages about the container,
// when it runs in the background; the file before it is beside it, as
// runwhp.log.1.
func (c *Container) DiagLogPath() string { return filepath.Join(c.dir, "runwhp.log") }

// LogPaths lists the container's logs and runwhp's, rotated files
// included.
func (c *Container) LogPaths() []string {
	var out []string
	for _, pattern := range []string{"log", "log.*", "runwhp.log", "runwhp.log.*"} {
		m, _ := filepath.Glob(filepath.Join(c.dir, pattern))
		out = append(out, m...)
	}
	return out
}

func (c *Container) lockPath() string { return filepath.Join(c.dir, "lock") }

// filesPath is the file that says the container's lock is held to serve
// its files, by a cp, export, diff or commit, not to run it.
func (c *Container) filesPath() string { return filepath.Join(c.dir, "files-held") }

// ServingFiles reports whether a cp, export, diff or commit holds the
// container's lock, as Lock.ServeFiles says.
func (c *Container) ServingFiles() bool {
	_, err := os.Stat(c.filesPath())
	return err == nil && c.Locked()
}

// Locked reports whether a runwhp holds the container's lock, which is to
// say it has a VM.
func (c *Container) Locked() bool {
	p, err := windows.UTF16PtrFromString(c.lockPath())
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return true
	}
	if err == nil {
		windows.CloseHandle(h)
	}
	return false
}

// inUse is Locked, but not for a lock only held for a moment, as refresh
// does to record how a container ended whose runwhp has gone.
func (c *Container) inUse() bool {
	for try := 0; c.Locked(); try++ {
		if try == 2 {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// NewID returns a new container ID: 64 random hex digits.
func NewID() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func isID(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

func (s *Store) dir(id string) string { return filepath.Join(s.root, "containers", id) }
func (s *Store) nameFile(name string) string {
	return filepath.Join(s.root, "names", name)
}

// CheckName checks a container name: Docker's rules, and a name Windows can
// keep as a file. Names are case-insensitive.
func CheckName(name string) error {
	if err := volume.CheckName(name); err != nil {
		return fmt.Errorf("invalid container name %q: use letters, digits, _, . and -, starting with a letter or digit", name)
	}
	return nil
}

// Create records a new container, with the state Creating, under cfg.ID
// and, unless it is empty, name. The record is made in the store's tmp
// directory and moved into place whole.
func (s *Store) Create(cfg *Config, name string) (*Container, error) {
	return s.CreateWith(cfg, name, State{Status: Creating})
}

// CreateWith is Create, with st, whose status must be Creating, as the
// container's first state: the process that makes a container and runs it
// records itself in one write.
func (s *Store) CreateWith(cfg *Config, name string, st State) (*Container, error) {
	if !isID(cfg.ID) {
		return nil, fmt.Errorf("invalid container ID %q", cfg.ID)
	}
	// A container given no name gets one, as Docker's do.
	generated := name == ""
	if generated {
		name = NewName(0)
	} else if err := CheckName(name); err != nil {
		return nil, err
	}
	for _, d := range []string{"tmp", "containers", "names"} {
		if err := os.MkdirAll(filepath.Join(s.root, d), 0o755); err != nil {
			return nil, err
		}
	}
	work, err := os.MkdirTemp(filepath.Join(s.root, "tmp"), "container-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	st.Status = Creating
	c := &Container{ID: cfg.ID, Name: name, Config: cfg, State: st, dir: work}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(work, "config.json"), append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(work, "state.json"), c.State); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(work, "name"), []byte(name), 0o644); err != nil {
		return nil, err
	}
	c.dir = s.dir(cfg.ID)
	if err := storefile.RenameNew(work, c.dir); err != nil {
		return nil, fmt.Errorf("recording container %s: %w", c.Short(), err)
	}
	// The name is reserved once the record is in place, so that a name
	// whose container is not there was left by one that is gone. A name
	// made up that another container has is made up again.
	for try := 1; ; try++ {
		err := s.reserve(c.Name, cfg.ID)
		if err == nil {
			return c, nil
		}
		if generated && errors.Is(err, ErrNameInUse) && try < 10 {
			c.Name = NewName(try)
			if err = os.WriteFile(filepath.Join(c.dir, "name"), []byte(c.Name), 0o644); err == nil {
				continue
			}
		}
		c.Name = ""
		s.Remove(c)
		return nil, err
	}
}

// reserve makes names\<name> hold id, unless another container has the
// name. An entry left by a container that is gone is taken over.
func (s *Store) reserve(name, id string) error {
	p := s.nameFile(name)
	for try := 0; ; try++ {
		err := createWith(p, []byte(id))
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) || try > 0 {
			return err
		}
		owner, rerr := readShared(p)
		if rerr != nil {
			return err
		}
		if string(owner) == id {
			return nil
		}
		if _, serr := os.Stat(s.dir(string(owner))); serr == nil || len(owner) == 0 {
			return fmt.Errorf("the name %q is already in use by container %.12s: %w", name, owner, ErrNameInUse)
		}
		os.Remove(p)
	}
}

// release removes names\<name> if it holds id.
func (s *Store) release(name, id string) {
	p := s.nameFile(name)
	if owner, err := readShared(p); err == nil && string(owner) == id {
		os.Remove(p)
	}
}

// Get reads the record of the container with the full ID id, without
// looking at whether it still runs.
func (s *Store) Get(id string) (*Container, error) {
	if !isID(id) {
		return nil, ErrNotFound
	}
	dir := s.dir(id)
	data, err := readShared(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%.12s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	c := &Container{ID: id, Config: &Config{}, dir: dir}
	if err := json.Unmarshal(data, c.Config); err != nil {
		return nil, fmt.Errorf("container %.12s: bad config.json: %w", id, err)
	}
	if data, err = readShared(filepath.Join(dir, "state.json")); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &c.State); err != nil {
		return nil, fmt.Errorf("container %.12s: bad state.json: %w", id, err)
	}
	if name, err := readShared(filepath.Join(dir, "name")); err == nil {
		c.Name = string(name)
	}
	return c, nil
}

// Name is the container's name, read afresh, or "" if it has none or is
// gone.
func (s *Store) Name(id string) string {
	if !isID(id) {
		return ""
	}
	name, err := readShared(filepath.Join(s.dir(id), "name"))
	if err != nil {
		return ""
	}
	return string(name)
}

// Resolve finds the container ref names: by its full ID, else its name,
// else a unique prefix of its ID. The state it returns is current: a
// container whose runwhp died is recorded as stopped.
func (s *Store) Resolve(ref string) (*Container, error) {
	c, err := s.resolve(ref)
	if err != nil {
		return nil, err
	}
	s.refresh(c)
	return c, nil
}

func (s *Store) resolve(ref string) (*Container, error) {
	if ref == "" {
		return nil, fmt.Errorf("no container given: %w", ErrNotFound)
	}
	if isID(ref) {
		if c, err := s.Get(ref); err == nil {
			return c, nil
		}
	}
	if CheckName(ref) == nil {
		if id, err := readShared(s.nameFile(ref)); err == nil {
			if c, err := s.Get(string(id)); err == nil && strings.EqualFold(c.Name, ref) {
				return c, nil
			}
		}
	}
	prefix := strings.ToLower(ref)
	if _, err := hex.DecodeString(prefix + strings.Repeat("0", len(prefix)%2)); err != nil || len(prefix) > 64 {
		return nil, fmt.Errorf("%s: %w", ref, ErrNotFound)
	}
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var match []string
	for _, id := range ids {
		if strings.HasPrefix(id, prefix) {
			match = append(match, id)
		}
	}
	switch len(match) {
	case 0:
		return nil, fmt.Errorf("%s: %w", ref, ErrNotFound)
	case 1:
		return s.Get(match[0])
	}
	return nil, fmt.Errorf("%s: %w", ref, ErrAmbiguous)
}

func (s *Store) ids() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "containers"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && isID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// Ended is Resolve for the ID of a container whose runwhp the caller knows
// to have gone, as wait does once it lets the lock go: another process
// holding the lock a moment, as one does to look at it or to record how it
// ended, is waited out rather than taken for its runwhp.
func (s *Store) Ended(id string) (*Container, error) {
	c, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	if c.State.Active() && !c.inUse() {
		s.settle(c, lockMoment)
	}
	return c, nil
}

// refresh brings c's state up to date with whether a runwhp still holds
// its lock. A container whose runwhp died without recording how it ended
// is recorded as stopped.
func (s *Store) refresh(c *Container) {
	if !c.State.Active() {
		return
	}
	var wait time.Duration
	if ended(c.State.Pid) {
		wait = lockGone
	} else if c.Locked() {
		return
	}
	s.settle(c, wait)
}

// ended reports whether the process pid has ended. A pid of 0, or one this
// process may not open, is taken to be running.
func ended(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// settle records how c ended, its runwhp gone, unless another process has;
// it waits up to wait for the lock, as another may hold it a moment.
func (s *Store) settle(c *Container, wait time.Duration) {
	if c.State.Status == Creating && !ended(c.State.Pid) && time.Since(c.Config.Created) < creatingGrace {
		return
	}
	l, err := s.lock(c, wait)
	if err != nil {
		return
	}
	defer l.Close()
	data, err := readShared(filepath.Join(c.dir, "state.json"))
	if err != nil {
		return
	}
	var st State
	if json.Unmarshal(data, &st) != nil {
		return
	}
	if st.Active() {
		// A record that was never finished has nothing to say; a container
		// being started again had ended before. One waiting to be started
		// again had ended, and how is recorded.
		switch {
		case st.Status == Restarting:
			st.Error = "runwhp's process ended while the container waited to be started again"
		case st.Status != Creating || !st.FinishedAt.IsZero():
			st.ExitCode = 255
			st.Error = "runwhp's process ended without recording how the container ended"
		}
		st.Status, st.Pid, st.GuestPid, st.Paused, st.Ports = Stopped, 0, 0, false, nil
		if st.FinishedAt.IsZero() {
			st.FinishedAt = time.Now().UTC()
		}
		l.WriteState(st)
	}
	c.State = st
}

// List returns every container, newest first, with its state current. It
// also removes what runwhps that died left behind: containers that were to
// be removed when they stopped, with their anonymous volumes, and records
// that were never finished. Those keep their volumes, for a prune: some may
// have been carried over from the container one was to replace, with what
// it kept there.
func (s *Store) List() ([]*Container, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var out, ended []*Container
	for _, id := range ids {
		c, err := s.Get(id)
		if err != nil {
			continue // being removed
		}
		// A record whose runwhp died while making it was never finished; one
		// that had stopped before and was being started again is kept.
		unfinished := c.State.Status == Creating && c.State.FinishedAt.IsZero()
		s.refresh(c)
		if !c.State.Active() && (c.Config.AutoRemove || unfinished) {
			if err := s.Remove(c); err == nil && c.Config.AutoRemove && !unfinished {
				ended = append(ended, c)
			}
			continue
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Config.Created.After(out[j].Config.Created) })
	// RemoveVolumes lists the containers itself, and finds none of these.
	for _, c := range ended {
		s.RemoveVolumes(c.Config)
	}
	return out, nil
}

// TrashPrefix begins the names of what Discard leaves in the store's tmp
// directory.
const TrashPrefix = "removed-"

// movedAside is called with where remove moved a container's files, for
// a test to hold one open there.
var movedAside = func(string) {}

// Remove deletes a container and everything it holds, unless a runwhp
// holds its lock.
func (s *Store) Remove(c *Container) error {
	return s.remove(c, true)
}

// Discard removes a container as Remove does, but leaves its files in
// the store's tmp directory, named with TrashPrefix, for a later runwhp to
// delete: deleting them takes milliseconds, which a run with --rm would
// otherwise spend before it exits.
func (s *Store) Discard(c *Container) error {
	return s.remove(c, false)
}

func (s *Store) remove(c *Container, now bool) error {
	if c.inUse() {
		return fmt.Errorf("container %s: %w", c.Short(), ErrRunning)
	}
	// Move it aside first, so that it is gone or whole, never half removed.
	// Windows will not rename a directory holding a file that is open
	// without FILE_SHARE_DELETE, as the lock of a running container is.
	var b [8]byte
	rand.Read(b[:])
	trash := filepath.Join(s.root, "tmp", TrashPrefix+hex.EncodeToString(b[:]))
	os.MkdirAll(filepath.Dir(trash), 0o755)
	// What still holds one of its files, once no runwhp holds its lock, lets
	// go soon: the runwhp that ran it, exiting after it gave the lock up,
	// or an antivirus scanner, say. A runwhp that is busy, as when many
	// run at once, can take a second or more to exit.
	var err error
	delay := 50 * time.Millisecond
	for deadline := time.Now().Add(removeRetry); ; delay = min(2*delay, 400*time.Millisecond) {
		if err = os.Rename(c.dir, trash); err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		if c.inUse() {
			return fmt.Errorf("container %s: %w", c.Short(), ErrRunning)
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(delay)
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", c.Short(), ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("removing container %s: %w", c.Short(), err)
	}
	if c.Name != "" {
		s.release(c.Name, c.ID)
	}
	movedAside(trash)
	if !now {
		return nil
	}
	// The container is gone once moved aside. Something that opens it
	// there, as a scanner may once it is moved, can keep it from being
	// deleted a while: what is left goes to a later runwhp, in the trash,
	// as Discard leaves it all.
	for try := 0; os.RemoveAll(trash) != nil && try < 4; try++ {
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// RemoveVolumes removes the anonymous volumes of c, a container that has
// been removed, or never was recorded, that no other container mounts, and
// returns their names.
func (s *Store) RemoveVolumes(c *Config) []string {
	var removed []string
	volumes := volume.Open(s.root)
	for _, v := range c.Volumes {
		if !v.Anonymous || v.Root != "" {
			continue
		}
		others, err := s.Referencing(v.Name)
		if err != nil || slices.ContainsFunc(others, func(o *Container) bool { return o.ID != c.ID }) {
			continue
		}
		// One that cannot be removed is left to a prune.
		if err := volumes.Remove(v.Name); err == nil {
			removed = append(removed, v.Name)
		}
	}
	return removed
}

// Rename gives a container a new name, which may differ from its old one
// only in case.
func (s *Store) Rename(c *Container, name string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	if err := s.reserve(name, c.ID); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(c.dir, "name"), []byte(name)); err != nil {
		if !strings.EqualFold(name, c.Name) {
			s.release(name, c.ID)
		}
		return err
	}
	if c.Name != "" && !strings.EqualFold(name, c.Name) {
		s.release(c.Name, c.ID)
	}
	if strings.EqualFold(name, c.Name) {
		// The names file keeps the case it was made with.
		writeAtomic(s.nameFile(name), []byte(c.ID))
	}
	c.Name = name
	return nil
}

// Referencing returns the containers that mount the named volume.
func (s *Store) Referencing(volumeName string) ([]*Container, error) {
	cs, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []*Container
	for _, c := range cs {
		for _, v := range c.Config.Volumes {
			if strings.EqualFold(v.Name, volumeName) {
				out = append(out, c)
				break
			}
		}
	}
	return out, nil
}

// Lock is a container's lock, held by the runwhp that runs it.
type Lock struct {
	c     *Container
	h     windows.Handle
	files bool // ServeFiles said so
}

// Lock takes c's lock, or returns ErrRunning if another runwhp holds it.
func (s *Store) Lock(c *Container) (*Lock, error) { return s.lock(c, lockMoment) }

// TryLock is Lock, but fails at once, with ErrRunning, while another holds
// the lock, as a running container's runwhp does, rather than wait a while
// for a runwhp that is ending to let go of it.
func (s *Store) TryLock(c *Container) (*Lock, error) { return s.lock(c, 0) }

// lock takes c's lock, trying for up to wait while another process holds
// it.
func (s *Store) lock(c *Container, wait time.Duration) (*Lock, error) {
	p, err := windows.UTF16PtrFromString(c.lockPath())
	if err != nil {
		return nil, err
	}
	var h windows.Handle
	deadline := time.Now().Add(wait)
	for delay := 10 * time.Millisecond; ; delay = min(2*delay, 100*time.Millisecond) {
		h, err = windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || !time.Now().Add(delay).Before(deadline) {
			break
		}
		time.Sleep(delay)
	}
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, fmt.Errorf("container %s: %w", c.Short(), ErrRunning)
	}
	if errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil, fmt.Errorf("%s: %w", c.Short(), ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("locking container %s: %w", c.Short(), err)
	}
	// A holder that ended without closing the lock left it.
	os.Remove(c.filesPath())
	return &Lock{c: c, h: h}, nil
}

// ServeFiles says, until the lock is closed, that it is held to serve the
// container's files rather than to run it: a start that finds the lock
// held then knows at once that it is refused, rather than that another
// start won.
func (l *Lock) ServeFiles() error {
	if err := os.WriteFile(l.c.filesPath(), nil, 0o644); err != nil {
		return err
	}
	l.files = true
	return nil
}

// WriteState records st as the container's state.
// WriteConfig replaces the container's configuration, as network connect
// and disconnect change it.
func (l *Lock) WriteConfig(cfg *Config) error {
	if err := writeJSON(filepath.Join(l.c.dir, "config.json"), cfg); err != nil {
		return err
	}
	l.c.Config = cfg
	return nil
}

func (l *Lock) WriteState(st State) error {
	if err := writeJSON(filepath.Join(l.c.dir, "state.json"), st); err != nil {
		return err
	}
	l.c.State = st
	return nil
}

// Inheritable lets a process this one starts inherit the lock's handle,
// which it then names to AdoptLock: the container is never unlocked
// between the two.
func (l *Lock) Inheritable() (windows.Handle, error) {
	if err := windows.SetHandleInformation(l.h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		return 0, fmt.Errorf("handing over container %s's lock: %w", l.c.Short(), err)
	}
	return l.h, nil
}

// AdoptLock takes over the lock of c that the process starting this one
// held, from the handle h it passed down, after checking that h is that
// lock.
func (s *Store) AdoptLock(c *Container, h windows.Handle) (*Lock, error) {
	var held, want windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &held); err != nil {
		return nil, fmt.Errorf("container %s's lock, handed over: %w", c.Short(), err)
	}
	p, err := windows.UTF16PtrFromString(c.lockPath())
	if err != nil {
		return nil, err
	}
	// Opening a file for its attributes alone needs no sharing.
	f, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("container %s's lock: %w", c.Short(), err)
	}
	err = windows.GetFileInformationByHandle(f, &want)
	windows.CloseHandle(f)
	if err != nil {
		return nil, err
	}
	if held.VolumeSerialNumber != want.VolumeSerialNumber || held.FileIndexHigh != want.FileIndexHigh || held.FileIndexLow != want.FileIndexLow {
		return nil, fmt.Errorf("the handle handed over is not container %s's lock", c.Short())
	}
	// Not to be passed on any further.
	windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0)
	return &Lock{c: c, h: h}, nil
}

// Close releases the lock.
func (l *Lock) Close() error {
	if l == nil || l.h == 0 {
		return nil
	}
	if l.files {
		os.Remove(l.c.filesPath())
		l.files = false
	}
	err := windows.CloseHandle(l.h)
	l.h = 0
	return err
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(data, '\n'))
}
