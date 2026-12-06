//go:build windows

package hostfs

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
)

// TestFloor times, with no guest, the Windows calls a file extracted by tar
// costs, each variant on files of its own. It runs only with
// RUNWHP_FLOOR=N, N files a variant, in RUNWHP_TEST_DIR or the temporary
// directory.
func TestFloor(t *testing.T) {
	var n int
	if _, err := fmt.Sscan(os.Getenv("RUNWHP_FLOOR"), &n); err != nil || n <= 0 {
		t.Skip("RUNWHP_FLOOR is not set")
	}
	dir := testDir(t)
	data := []byte("file 1 1\n")
	ea := lxMetadata(0, 0, fuse.ModeFile|0o600)
	eaSet := lxMetadata(0, 0, fuse.ModeFile|0o644)
	access := uint32(statAccess | windows.FILE_GENERIC_WRITE)
	type step struct {
		name string
		d    []time.Duration
	}
	run := func(variant string, file func(p path, time func(string, func() error))) {
		sub := filepath.Join(dir, variant)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		base := ntPath(`\\?\` + sub)
		steps := map[string]*step{}
		var order []string
		var total []time.Duration
		for i := 0; i < n; i++ {
			start := qpc()
			file(base.child(fmt.Sprintf("f%d", i)), func(name string, f func() error) {
				s := qpc()
				if err := f(); err != nil {
					t.Fatalf("%s %s: %v", variant, name, err)
				}
				st := steps[name]
				if st == nil {
					st = &step{name: name}
					steps[name] = st
					order = append(order, name)
				}
				st.d = append(st.d, qpc()-s)
			})
			total = append(total, qpc()-start)
		}
		line := fmt.Sprintf("%-22s total %s |", variant, med(total))
		for _, name := range order {
			line += fmt.Sprintf(" %s %s", name, med(steps[name].d))
		}
		t.Log(line)
	}
	var h windows.Handle
	create := func(p path, extra []byte, attrs uint32) func() error {
		return func() (err error) {
			h, _, err = open(p, access, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, attrs, extra)
			return err
		}
	}
	write := func() error {
		var done uint32
		return windows.WriteFile(h, data, &done, &windows.Overlapped{})
	}
	stat := func() error { _, err := statHandle(h); return err }
	closeH := func() error { return windows.CloseHandle(h) }
	now := filetime(time.Now())

	run("create+close", func(p path, tm func(string, func() error)) {
		tm("create", create(p, nil, windows.FILE_ATTRIBUTE_NORMAL))
		tm("close", closeH)
	})
	run("createEA+close", func(p path, tm func(string, func() error)) {
		tm("create", create(p, ea, windows.FILE_ATTRIBUTE_NORMAL))
		tm("close", closeH)
	})
	run("createEA+write+close", func(p path, tm func(string, func() error)) {
		tm("create", create(p, ea, windows.FILE_ATTRIBUTE_NORMAL))
		tm("write", write)
		tm("close", closeH)
	})
	// What i36 does: create, stat, write, then three SETATTRs that each
	// reopen by path and stat twice, then close.
	run("i36", func(p path, tm func(string, func() error)) {
		tm("create", create(p, ea, windows.FILE_ATTRIBUTE_NORMAL))
		tm("stat", stat)
		tm("write", write)
		for _, what := range []string{"times", "owner", "mode"} {
			var h2 windows.Handle
			tm(what+".open", func() (err error) {
				h2, _, err = open(p, statAccess|windows.FILE_WRITE_ATTRIBUTES|windows.FILE_WRITE_EA, windows.FILE_OPEN, 0, 0, nil)
				return err
			})
			tm(what+".stat", func() error { _, err := statHandle(h2); return err })
			switch what {
			case "times":
				tm(what+".set", func() error { return setBasic(h2, now, now, 0) })
			case "owner", "mode":
				tm(what+".set", func() error { return setEA(h2, eaSet) })
			}
			tm(what+".stat2", func() error { _, err := statHandle(h2); return err })
			tm(what+".close", func() error { return windows.CloseHandle(h2) })
		}
		tm("close", closeH)
	})
	// The same work on the guest's handle, with the metadata in one EA
	// write and one basic-info write at close.
	run("folded", func(p path, tm func(string, func() error)) {
		tm("create", func() (err error) {
			h, _, err = open(p, access|windows.FILE_WRITE_EA, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, windows.FILE_ATTRIBUTE_NORMAL, ea)
			return err
		})
		tm("stat", stat)
		tm("write", write)
		tm("ea", func() error { return setEA(h, eaSet) })
		tm("basic", func() error { return setBasic(h, now, now, 0) })
		tm("close", closeH)
	})
	// The same with the metadata and the close on another goroutine, as
	// the closers do: what that does to the next create.
	bg := make(chan windows.Handle, 64)
	done := make(chan struct{})
	go func() {
		for h := range bg {
			setEA(h, eaSet)
			setBasic(h, now, now, 0)
			windows.CloseHandle(h)
		}
		close(done)
	}()
	run("folded-bg", func(p path, tm func(string, func() error)) {
		tm("create", func() (err error) {
			h, _, err = open(p, access|windows.FILE_WRITE_EA, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, windows.FILE_ATTRIBUTE_NORMAL, ea)
			return err
		})
		tm("write", write)
		bg <- h
	})
	run("noEA-bg", func(p path, tm func(string, func() error)) {
		tm("create", func() (err error) {
			h, _, err = open(p, access|windows.FILE_WRITE_EA, windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, windows.FILE_ATTRIBUTE_NORMAL, nil)
			return err
		})
		tm("write", write)
		bg <- h
	})
	close(bg)
	<-done
	run("negative-lookup", func(p path, tm func(string, func() error)) {
		tm("query", func() error {
			if _, err := statPath(p); err == nil {
				return fmt.Errorf("%s exists", p)
			}
			return nil
		})
	})

	// Removing: what unlink does today, and with the type checked by the
	// open's options.
	files := func(variant string) []path {
		var ps []path
		base := ntPath(`\\?\` + filepath.Join(dir, variant))
		for i := 0; i < n; i++ {
			ps = append(ps, base.child(fmt.Sprintf("f%d", i)))
		}
		return ps
	}
	unlinks := files("createEA+close")
	i := 0
	run("unlink-i36", func(_ path, tm func(string, func() error)) {
		p := unlinks[i]
		i++
		tm("open", func() (err error) {
			h, _, err = open(p, statAccess|windows.DELETE|windows.FILE_WRITE_ATTRIBUTES, windows.FILE_OPEN, 0, 0, nil)
			return err
		})
		tm("stat", stat)
		tm("remove", func() error { return remove(h) })
		tm("close", closeH)
	})
	unlinks, i = files("createEA+write+close"), 0
	run("unlink-nostat", func(_ path, tm func(string, func() error)) {
		p := unlinks[i]
		i++
		tm("open", func() (err error) {
			h, _, err = open(p, windows.DELETE|windows.FILE_WRITE_ATTRIBUTES, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, 0, nil)
			return err
		})
		tm("remove", func() error { return remove(h) })
		tm("close", closeH)
	})
}

var (
	procQPC = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryPerformanceCounter")
	qpcFreq = func() int64 {
		var f int64
		windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&f)))
		return f
	}()
)

// qpc is the time from the performance counter: Go's clock on Windows
// moves in steps of about 0.5 ms.
func qpc() time.Duration {
	var c int64
	procQPC.Call(uintptr(unsafe.Pointer(&c)))
	return time.Duration(c * 1e9 / qpcFreq)
}

func med(d []time.Duration) string {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return fmt.Sprintf("%dus", s[len(s)/2].Microseconds())
}
