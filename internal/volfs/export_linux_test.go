package volfs

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/ext4"
	"github.com/quasidock/runwhp/internal/fuse"
)

func TestParseLockLine(t *testing.T) {
	for _, tc := range []struct {
		line, kind string
		want       LockRange
		ok         bool
	}{
		{"\t1: OFDLCK ADVISORY  WRITE -1 07:00:12 1 3", "OFDLCK", LockRange{Type: unix.F_WRLCK, Start: 1, Len: 3}, true},
		{"\t1: OFDLCK ADVISORY  READ -1 07:00:12 0 EOF", "OFDLCK", LockRange{Type: unix.F_RDLCK}, true},
		{"\t1: FLOCK  ADVISORY  READ 1416 07:00:12 0 EOF", "FLOCK", LockRange{Type: unix.F_RDLCK}, true},
		{"\t1: FLOCK  ADVISORY  READ 1416 07:00:12 0 EOF", "OFDLCK", LockRange{}, false},
		{"\t1: -> OFDLCK ADVISORY  WRITE -1 07:00:12 0 EOF", "OFDLCK", LockRange{}, false},
	} {
		got, ok, err := parseLockLine(tc.line, tc.kind)
		if err != nil || ok != tc.ok || got != tc.want {
			t.Errorf("%q as %s: %+v %v %v, want %+v %v", tc.line, tc.kind, got, ok, err, tc.want, tc.ok)
		}
	}
	if _, _, err := parseLockLine("\t1: OFDLCK ADVISORY  WRITE -1 07:00:12 5 3", "OFDLCK"); err == nil {
		t.Error("a lock ending before it starts was taken")
	}
}

// moved is what a guest had of a session, to check after it moved.
type moved struct {
	file, dir, sub uint64 // nodes
	fh, dfh        uint64 // a file open for writing, a listing half read
	sent           []string
	pos            uint64
}

// prepare makes files in s, opens some, locks some, and half reads a
// listing, as a guest would have.
func prepare(t *testing.T, s *Session) moved {
	t.Helper()
	var m moved
	e, fh := create(t, s, root, fuse.RootID, "f", 0o644)
	m.file, m.fh = e.Node, fh
	if _, err := s.Write(root, e.Node, fh, 0, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	d, err := s.Mkdir(root, fuse.RootID, "d", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	m.dir = d.Node
	sub, err := s.Mkdir(root, d.Node, "sub", 0o755)
	if err != nil {
		t.Fatal(err)
	}
	m.sub = sub.Node
	for i := range 200 {
		_, h := create(t, s, root, d.Node, fmt.Sprintf("n%03d", i), 0o644)
		s.Release(0, h)
	}
	// An owner's POSIX lock on bytes 1-3, and a flock.
	if err := s.Setlk(root, e.Node, fh, 7, fuse.Lock{Start: 1, End: 3, Type: fuse.LockWrite}, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Setlk(root, e.Node, fh, 0, fuse.Lock{Type: fuse.LockRead}, fuse.LockFlock, false); err != nil {
		t.Fatal(err)
	}
	m.dfh, err = s.Opendir(root, d.Node)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Readdir(root, d.Node, m.dfh, 0, false, func(de fuse.DirEntry) bool {
		if len(m.sent) == 50 {
			return false
		}
		m.sent = append(m.sent, de.Name)
		m.pos = de.Off
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return m
}

// check checks that s, imported, has what prepare left.
func check(t *testing.T, s *Session, m moved) {
	t.Helper()
	buf := make([]byte, 16)
	if n, err := s.Read(root, m.file, m.fh, 0, buf); err != nil || string(buf[:n]) != "hello" {
		t.Errorf("read of the handle moved: %q %v", buf[:n], err)
	}
	if _, err := s.Write(root, m.file, m.fh, 5, []byte("!")); err != nil {
		t.Errorf("write to the handle moved: %v", err)
	}
	if a, err := s.Getattr(root, m.sub); err != nil || a.Mode&fuse.ModeType != fuse.ModeDir {
		t.Errorf("getattr of a node moved: %+v %v", a, err)
	}
	if e, err := s.Lookup(root, m.dir, "sub"); err != nil || e.Node != m.sub {
		t.Errorf("lookup after the move: %+v %v", e, err)
	}
	// The owner's lock holds against another owner, and the flock against
	// an exclusive one.
	other := m.v2session(t, s)
	of, err := other.Lookup(root, fuse.RootID, "f")
	if err != nil {
		t.Fatal(err)
	}
	ofh, err := other.Open(root, of.Node, unix.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Setlk(root, of.Node, ofh, 9, fuse.Lock{Start: 2, End: 2, Type: fuse.LockRead}, 0, false); !errors.Is(err, fuse.EAGAIN) {
		t.Errorf("another owner's lock on a byte held: %v", err)
	}
	if err := other.Setlk(root, of.Node, ofh, 0, fuse.Lock{Type: fuse.LockWrite}, fuse.LockFlock, false); !errors.Is(err, fuse.EAGAIN) {
		t.Errorf("an exclusive flock against the one held: %v", err)
	}
	// The listing goes on where it was.
	seen := map[string]bool{}
	for _, n := range m.sent {
		seen[n] = true
	}
	more := 0
	if err := s.Readdir(root, m.dir, m.dfh, m.pos, false, func(de fuse.DirEntry) bool {
		if seen[de.Name] {
			t.Errorf("listed again after the move: %s", de.Name)
		}
		seen[de.Name] = true
		more++
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 203 { // ., .., sub and 200 files
		t.Errorf("%d names in all after the move (%d after it), want 203", len(seen), more)
	}
}

// v2session opens another session on s's volume, closed with the test.
func (m moved) v2session(t *testing.T, s *Session) *Session {
	o := s.v.NewSession()
	t.Cleanup(o.Close)
	return o
}

func exportClose(t *testing.T, s *Session) SessionState {
	t.Helper()
	st, err := s.Export("tok", fuse.StreamState{Replayer: 42, Breakers: []uint32{7}})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return st
}

func resume(t *testing.T, v *Volume, st SessionState) *Session {
	t.Helper()
	if lost, err := v.Import([]SessionState{st}); err != nil || len(lost) != 0 {
		t.Fatalf("import: lost %q, %v", lost, err)
	}
	s, stream, ok := v.Resume("tok")
	if !ok || stream.Replayer != 42 || len(stream.Breakers) != 1 {
		t.Fatalf("resume: %v %+v", ok, stream)
	}
	t.Cleanup(s.Close)
	if _, _, again := v.Resume("tok"); again {
		t.Error("a session was resumed twice")
	}
	return s
}

// TestExportImport moves a session to another Volume on the same
// directory, as when the guest that served it hands it on.
func TestExportImport(t *testing.T) {
	v, dir := volume(t)
	s := v.NewSession()
	m := prepare(t, s)
	st := exportClose(t, s)
	if len(st.Handles) != 2 {
		t.Errorf("%d handles exported, want 2", len(st.Handles))
	}
	v2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer v2.Close()
	check(t, resume(t, v2, st), m)
}

// TestExportImportRemount moves a session between two mounts of an ext4
// disk, one unmounted before the other is made, as two guests have it: the
// nodes come back by path or handle, and a file removed while open is
// gone.
func TestExportImportRemount(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root: run it in a privileged container")
	}
	img := filepath.Join(t.TempDir(), "disk.ext4")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	f.Truncate(64 << 20)
	if err := ext4.Format(f, 64<<20, ext4.Options{Journal: true}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command("losetup", "-f", "--show", img).CombinedOutput()
	if err != nil {
		t.Skipf("no loop device: %v %s", err, out)
	}
	loop := strings.TrimSpace(string(out))
	defer exec.Command("losetup", "-d", loop).Run()
	a, b := t.TempDir(), t.TempDir()
	if err := unix.Mount(loop, a, "ext4", 0, ""); err != nil {
		t.Skipf("mount: %v", err)
	}
	va, err := Open(a)
	if err != nil {
		t.Fatal(err)
	}
	s := va.NewSession()
	m := prepare(t, s)
	// A file renamed after it was looked up comes back by its handle; one
	// removed while open is lost.
	if err := s.Rename(root, fuse.RootID, "d", fuse.RootID, "d2", 0); err != nil {
		t.Fatal(err)
	}
	o, ofh := create(t, s, root, fuse.RootID, "orphan", 0o644)
	if err := s.Unlink(root, fuse.RootID, "orphan"); err != nil {
		t.Fatal(err)
	}
	st, err := s.Export("tok", fuse.StreamState{Replayer: 42, Breakers: []uint32{7}})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	va.Close()
	if err := unix.Unmount(a, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(loop, b, "ext4", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(b, unix.MNT_DETACH)
	vb, err := Open(b)
	if err != nil {
		t.Fatal(err)
	}
	defer vb.Close()
	lost, err := vb.Import([]SessionState{st})
	if err != nil || len(lost) != 2 { // the orphan's node and its handle
		t.Fatalf("import: lost %q, %v; want 2", lost, err)
	}
	s2, _, _ := vb.Resume("tok")
	defer s2.Close()
	check(t, s2, m)
	if _, err := s2.Getattr(root, o.Node); !errors.Is(err, fuse.ESTALE) {
		t.Errorf("getattr of the orphan: %v, want ESTALE", err)
	}
	if _, err := s2.Read(root, o.Node, ofh, 0, make([]byte, 4)); !errors.Is(err, fuse.EBADF) {
		t.Errorf("read of the orphan's handle: %v, want EBADF", err)
	}
}

func TestDropImported(t *testing.T) {
	v, _ := volume(t)
	s := v.NewSession()
	prepare(t, s)
	st := exportClose(t, s)
	if _, err := v.Import([]SessionState{st}); err != nil {
		t.Fatal(err)
	}
	if v.Imported() != 1 || v.DropImported() != 1 || v.Imported() != 0 {
		t.Error("the imported session was not dropped")
	}
}

// Hold ends a session's lock waiters with ErrMoving, which gets them no
// reply, so their guest sends them again to the session's new server.
func TestHold(t *testing.T) {
	v, _ := volume(t)
	a, b := session(t, v), session(t, v)
	e, fha := create(t, a, root, fuse.RootID, "f", 0o644)
	eb, err := b.Lookup(root, fuse.RootID, "f")
	if err != nil {
		t.Fatal(err)
	}
	fhb, err := b.Open(root, eb.Node, unix.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	whole := fuse.Lock{Type: fuse.LockWrite, End: fuse.LockToEnd}
	if err := a.Setlk(root, e.Node, fha, 1, whole, 0, false); err != nil {
		t.Fatal(err)
	}
	w := make(chan error, 1)
	go func() { w <- b.Setlk(root, eb.Node, fhb, 2, whole, 0, true) }()
	select {
	case err := <-w:
		t.Fatalf("the waiter returned while the lock was held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	b.Hold()
	select {
	case err := <-w:
		if !errors.Is(err, fuse.ErrMoving) {
			t.Fatalf("the waiter of a session held: %v, want ErrMoving", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter was not ended by Hold")
	}
	if err := b.Setlk(root, eb.Node, fhb, 2, whole, 0, true); !errors.Is(err, fuse.ErrMoving) {
		t.Errorf("a wait after Hold: %v", err)
	}
	if err := b.Setlk(root, eb.Node, fhb, 2, whole, 0, false); !errors.Is(err, fuse.EAGAIN) {
		t.Errorf("a try after Hold: %v, want EAGAIN", err)
	}
}

// Each of a process's volumes makes files with the mode asked, whichever
// threads make those of the volumes before it.
func TestKeepUmaskOfEach(t *testing.T) {
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	for i := range 20 {
		v, dir := volume(t)
		if err := v.KeepUmask(2); err != nil {
			t.Fatal(err)
		}
		s := session(t, v)
		_, fh := create(t, s, root, fuse.RootID, "f", 0o666)
		s.Release(0, fh)
		fi, err := os.Lstat(filepath.Join(dir, "f"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != 0o666 {
			t.Fatalf("volume %d: mode %v, want %v", i, fi.Mode(), os.FileMode(0o666))
		}
	}
}

// A volume that keeps the process's umask still makes files with the mode
// asked, and leaves the umask alone.
func TestKeepUmask(t *testing.T) {
	v, dir := volume(t)
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	if err := v.KeepUmask(2); err != nil {
		t.Fatal(err)
	}
	s := session(t, v)
	// Modes the umask takes nothing from are made without those threads.
	if _, err := s.Mkdir(root, fuse.RootID, "d755", 0o755); err != nil {
		t.Fatal(err)
	}
	_, fh := create(t, s, root, fuse.RootID, "f", 0o666)
	s.Release(0, fh)
	if _, err := s.Mkdir(root, fuse.RootID, "d", 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mknod(root, fuse.RootID, "p", unix.S_IFIFO|0o666, 0); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"d755": os.ModeDir | 0o755, "f": 0o666, "d": os.ModeDir | 0o777, "p": os.ModeNamedPipe | 0o666} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s: mode %v, want %v", name, fi.Mode(), want)
		}
	}
	if got := unix.Umask(0o022); got != 0o022 {
		t.Errorf("the process's umask is %#o after serving, want 0o022", got)
	}
}
