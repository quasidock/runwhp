//go:build windows

package vmm

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/ctrllink"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volume"
)

// TestFreeBSDShares opens the folders of a container with plain shares, a
// delegated one, which Mounts numbers from 0 again, and volumes, one of
// them a folder: init has one file system with all of them.
func TestFreeBSDShares(t *testing.T) {
	root, a, b, d, v := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(b, "f"), nil, 0o644)
	store := volume.Open(root)
	if _, err := store.CreateOpts("disk", volume.Options{Size: 1 << 30, Driver: map[string]string{"type": volume.KindUFS}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateOpts("folder", volume.Options{Driver: map[string]string{"type": "none", "o": "bind,ro", "device": v}}); err != nil {
		t.Fatal(err)
	}
	cfg := &container.Config{
		Shares:  []container.Share{{Path: a}, {Path: d, Delegated: true}, {Path: filepath.Join(b, "f"), File: true, ReadOnly: true}},
		Volumes: []container.Volume{{Name: "disk"}, {Name: "folder"}, {Name: "missing"}},
		Mounts: []guestspec.Mount{
			{Target: "/a", Share: 0}, {Target: "/d", Share: 0, Delegated: true}, {Target: "/f", Share: 1, File: true, ReadOnly: true},
			{Target: "/disk", Kind: guestspec.MountVolume, Volume: 0}, {Target: "/folder", Kind: guestspec.MountVolume, Volume: 1}, {Target: "/t", Kind: guestspec.MountTmpfs},
		},
	}
	s, err := openFreeBSDShares(root, cfg, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close(t.Logf)
	if len(s.bound) != 1 || !s.bound[1] {
		t.Errorf("the volumes that are folders: %v", s.bound)
	}
	want := map[string]guestspec.Mount{
		"/a": {Share: 0}, "/f": {Share: 1, File: true, ReadOnly: true}, "/d": {Share: 2}, "/folder": {Share: 3, ReadOnly: true, CopyUp: true},
	}
	for _, m := range s.mounts {
		w, ok := want[m.Target]
		if !ok {
			if m.Kind == guestspec.MountBind {
				t.Errorf("%s is a host folder", m.Target)
			}
			continue
		}
		if m.Kind != guestspec.MountBind || m.Share != w.Share || m.File != w.File || m.ReadOnly != w.ReadOnly || m.CopyUp != w.CopyUp || m.Delegated {
			t.Errorf("%s is %+v, want %+v", m.Target, m, w)
		}
	}
	if cfg.Mounts[1].Share != 0 || !cfg.Mounts[1].Delegated {
		t.Error("the container's configuration changed")
	}

	none, err := openFreeBSDShares(root, &container.Config{Mounts: cfg.Mounts[5:]}, t.Logf)
	if err != nil || none.fs != nil || len(none.mounts) != 1 {
		t.Errorf("without folders: %+v, %v", none, err)
	}
	none.close(t.Logf)
}

// Slots are shared out among a guest's sessions, by its vCPUs, and take no
// more of its memory than it can spare.
func TestSlotsOf(t *testing.T) {
	names := []string{guestspec.StreamShares}
	for i := range 12 {
		names = append(names, guestspec.VolumeStream(i))
	}
	slices.Sort(names)
	if names[0] != guestspec.StreamShares {
		t.Fatalf("a volume's stream sorts before the host folders': %q", names)
	}
	count := func(of []string) (shares, volumes, all int) {
		seen := map[string]bool{}
		for _, name := range of {
			if seen[name] = true; name == guestspec.StreamShares {
				shares++
			}
		}
		return shares, len(seen) - min(shares, 1), len(of)
	}
	for _, c := range []struct {
		sessions, cpus       int
		memory               uint64
		shares, volumes, all int
	}{
		{0, 4, 2 << 30, 0, 0, 0},
		{1, 1, 2 << 30, 1, 0, 1},
		{1, 4, 2 << 30, 4, 0, 4},
		{1, 16, 2 << 30, maxShareSlots, 0, maxShareSlots},
		{3, 2, 2 << 30, 2, 2, 6},
		{3, 16, 2 << 30, maxShareSlots, 2, maxShareSlots + 2*maxVolumeSlots},
		{13, 16, 2 << 30, maxShareSlots, 8, maxSlots},
		// A slot takes a little over half a MiB.
		{13, 16, 64 << 20, 7, 0, 7},
		{13, 1, 64 << 20, 1, 6, 7},
		{1, 4, 8 << 20, 0, 0, 0},
	} {
		of := slotsOf(names[:c.sessions], c.cpus, c.memory)
		if s, v, n := count(of); s != c.shares || v != c.volumes || n != c.all {
			t.Errorf("%d sessions, %d vCPUs, %d MiB: %d slots, %d for host folders, %d volumes with some: %q", c.sessions, c.cpus, c.memory>>20, n, s, v, of)
		}
	}
}

// pipeConn is a connection of the control link's in a test.
type pipeConn struct{ net.Conn }

func (c pipeConn) CloseWrite() error { return c.Close() }

// openedSession is a session that says when it has its stream.
type openedSession chan struct{}

func (s openedSession) ServeSlot(req, reply []byte) (uint32, bool) { return 0, false }
func (s openedSession) serve(io.ReadWriter, func(string, ...any))  { close(s) }
func (s openedSession) close(func(string, ...any))                 {}

// lineWriter hands on what is written to it.
type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

// TestStreamsApart opens a stream that does not say what it is for before the
// next has been taken, as init does when it is held up between the two with
// the guest's only vCPU: both are taken, but a second of one name is not.
func TestStreamsApart(t *testing.T) {
	shares, stdout := make(openedSession), make(lineWriter, 1)
	g := &freebsdGuest{sessions: map[string]freebsdSession{guestspec.StreamShares: shares}, stdout: stdout, logf: t.Logf}
	conns := make(chan ctrllink.Conn, 3)
	var outputs sync.WaitGroup
	go g.streams(func() (ctrllink.Conn, error) {
		if c, ok := <-conns; ok {
			return c, nil
		}
		return nil, net.ErrClosed
	}, &outputs)
	open := func() net.Conn {
		guest, host := net.Pipe()
		t.Cleanup(func() { guest.Close() })
		conns <- pipeConn{host}
		return guest
	}
	out := open()
	go fmt.Fprintf(open(), "{\"stream\":%q}\n", guestspec.StreamShares)
	select {
	case <-shares:
	case <-time.After(3 * time.Second):
		t.Fatal("the host folders' stream waits for the one before it")
	}
	fmt.Fprintf(out, "{\"stream\":%q}\nready\n", guestspec.PortStdout)
	if got := <-stdout; got != "ready\n" {
		t.Errorf("the output is %q", got)
	}
	out.Close()
	again := open()
	fmt.Fprintf(again, "{\"stream\":%q}\n", guestspec.PortStdout)
	if _, err := again.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("a second stream for the output: %v, want it closed", err)
	}
	close(conns)
	outputs.Wait()
}
