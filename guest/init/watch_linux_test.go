//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestParseInotifyFdinfo(t *testing.T) {
	info := "pos:\t0\nflags:\t02000000\nmnt_id:\t15\nino:\t1057\n" +
		"inotify wd:3 ino:6000000000185c81 sdev:19 mask:fee ignored_mask:0 fhandle-bytes:c fhandle-type:81 f_handle:000000000500000000000000\n" +
		"inotify wd:2 ino:6000000000185c80 sdev:19 mask:fee ignored_mask:0\n" +
		"inotify wd:1 ino:2 sdev:800001 mask:fee ignored_mask:0\n" +
		"inotify wd:9 ino:zz sdev:19 mask:fee\n"
	out := map[uint64]map[uint64]bool{}
	parseInotifyFdinfo(info, out)
	if len(out) != 2 || len(out[0x19]) != 2 || !out[0x19][0x6000000000185c81] || !out[0x19][0x6000000000185c80] || !out[0x800001][2] {
		t.Errorf("parsed %v", out)
	}
}

func TestKernelDev(t *testing.T) {
	if got := kernelDev(unix.Mkdev(0, 0x19)); got != 0x19 {
		t.Errorf("0:25 is %#x, want 0x19", got)
	}
	if got := kernelDev(unix.Mkdev(8, 0x1234)); got != 8<<20|0x1234 {
		t.Errorf("8:0x1234 is %#x", got)
	}
}

func TestWatchWants(t *testing.T) {
	fs := &watchFS{dev: 0x19}
	s := &watchServer{watched: map[uint64]map[uint64]bool{0x19: {10: true, 20: true}, 0x20: {30: true}}}
	for _, tc := range []struct {
		c    guestspec.WatchChange
		want bool
	}{
		{guestspec.WatchChange{Path: "a", Ino: 10, Dir: 99}, true},             // the file watched
		{guestspec.WatchChange{Path: "a", Ino: 11, Dir: 20}, true},             // its directory
		{guestspec.WatchChange{Path: "a", Ino: 11, Dir: 21}, false},            // neither
		{guestspec.WatchChange{Path: "a", Ino: 11, Dir: 21, OldDir: 20}, true}, // the directory it left
		{guestspec.WatchChange{Path: "a", Ino: 30, Dir: 30}, false},            // another file system's
		{guestspec.WatchChange{Path: "a"}, false},                              // in a directory the guest does not know
		{guestspec.WatchChange{Path: "", Ino: 10}, true},                       // a file share's file
		{guestspec.WatchChange{Path: "", Ino: 12}, false},
	} {
		if got := s.wants(fs, tc.c); got != tc.want {
			t.Errorf("%+v: %v, want %v", tc.c, got, tc.want)
		}
	}
	if (&watchServer{watched: map[uint64]map[uint64]bool{}}).wants(fs, guestspec.WatchChange{Path: "a"}) {
		t.Error("nothing watched, yet wanted")
	}
}

// events reads what inotify raised for dir within a moment.
func events(t *testing.T, fd int) []string {
	t.Helper()
	var out []string
	buf := make([]byte, 64<<10)
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		n, err := unix.Read(fd, buf)
		if err == unix.EAGAIN {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
			name := strings.TrimRight(string(buf[off+syscall.SizeofInotifyEvent:off+syscall.SizeofInotifyEvent+int(ev.Len)]), "\x00")
			var m []string
			for _, b := range []struct {
				m uint32
				n string
			}{{unix.IN_CREATE, "CREATE"}, {unix.IN_DELETE, "DELETE"}, {unix.IN_MODIFY, "MODIFY"}, {unix.IN_OPEN, "OPEN"},
				{unix.IN_CLOSE_WRITE, "CLOSE_WRITE"}, {unix.IN_MOVED_FROM, "MOVED_FROM"}, {unix.IN_MOVED_TO, "MOVED_TO"}, {unix.IN_ISDIR, "ISDIR"}} {
				if ev.Mask&b.m != 0 {
					m = append(m, b.n)
				}
			}
			out = append(out, strings.Join(m, "|")+" "+name)
			off += syscall.SizeofInotifyEvent + int(ev.Len)
		}
	}
	return out
}

// Each change's syscalls raise the events a watcher expects. Here, on a
// file system with no replay server, the changes are made; under hostfs,
// they are answered as made already.
func TestReplayChangeEvents(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root, for trusted extended attributes")
	}
	dir := t.TempDir()
	root, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(root)
	if err := unix.Fsetxattr(root, "trusted.runwhp.test", []byte("x"), 0); err != nil {
		t.Skipf("no trusted extended attributes here: %v", err)
	}
	os.Mkdir(filepath.Join(dir, "0"), 0o755)
	ifd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(ifd)
	if _, err := unix.InotifyAddWatch(ifd, filepath.Join(dir, "0"), unix.IN_ALL_EVENTS&^unix.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		c    guestspec.WatchChange
		want string
	}{
		{guestspec.WatchChange{Op: guestspec.WatchCreate, Path: "f", Mode: unix.S_IFREG}, "CREATE f"},
		{guestspec.WatchChange{Op: guestspec.WatchModify, Path: "f", Size: 0}, "OPEN f,MODIFY f,CLOSE_WRITE f"},
		{guestspec.WatchChange{Op: guestspec.WatchCreate, Path: "f"}, "OPEN f,MODIFY f,CLOSE_WRITE f"}, // known: EEXIST
		{guestspec.WatchChange{Op: guestspec.WatchCreate, Path: "d", Mode: unix.S_IFDIR}, "CREATE|ISDIR d"},
		{guestspec.WatchChange{Op: guestspec.WatchRename, Path: "g", Old: "f", Mode: unix.S_IFREG}, "MOVED_FROM f,MOVED_TO g"},
		{guestspec.WatchChange{Op: guestspec.WatchRemove, Path: "g"}, "DELETE g"},
		{guestspec.WatchChange{Op: guestspec.WatchRemove, Path: "d"}, "DELETE|ISDIR d"}, // type unknown: EISDIR, then rmdir
		{guestspec.WatchChange{Op: guestspec.WatchCreate, Path: "l", Mode: unix.S_IFLNK}, "CREATE l"},
		{guestspec.WatchChange{Op: guestspec.WatchModify, Path: "l", Mode: unix.S_IFLNK}, ""}, // not replayed
	} {
		rel := func(p string) string { return "0/" + p }
		err := replayChange(root, tc.c, rel(tc.c.Path), rel(tc.c.Old))
		if tc.want == "" {
			if err == nil {
				t.Errorf("%+v replayed", tc.c)
			}
			continue
		}
		if err != nil {
			t.Errorf("%+v: %v", tc.c, err)
		}
		if got := strings.Join(events(t, ifd), ","); got != tc.want {
			t.Errorf("%+v raised %q, want %q", tc.c, got, tc.want)
		}
	}
}
