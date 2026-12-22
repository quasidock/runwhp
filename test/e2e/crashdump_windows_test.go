//go:build windows

package e2e

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Twice a runwhp found Windows's heap corrupt: in iteration 44's matrix,
// an access violation in RtlFreeHeap as it ended, and in iteration 51's,
// a build that ended with STATUS_HEAP_CORRUPTION in a step, which left no
// trace, as Go turns Windows Error Reporting off in each of its programs.
// GOTRACEBACK=wer turns it back on, and Windows then writes a minidump of
// a program that fails so to %LOCALAPPDATA%\CrashDumps, keeping the last
// ten; keepCrashDumps copies those of runwhp and the shim to out/e2e-hangs
// as the tests end, and the run fails if there are any. The dump that left
// in iteration 57's matrix told the cause: see vm's TestTeardownHeap.

// enableCrashDumps has the processes the tests start leave a dump should
// they crash, unless GOTRACEBACK is set already.
func enableCrashDumps() {
	if _, ok := os.LookupEnv("GOTRACEBACK"); !ok {
		os.Setenv("GOTRACEBACK", "wer")
	}
}

// crash is a process that ended by a fault, as its dump tells it.
type crash struct {
	dump string // the dump's path
	at   time.Time
	what string // the exception and the command line
}

// crashesSince lists the dumps in dir of programs whose names start with
// one of prefixes, written since start.
func crashesSince(dir string, start time.Time, prefixes ...string) []crash {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found []crash
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if !strings.HasSuffix(name, ".dmp") || !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(start) {
			continue
		}
		c := crash{dump: filepath.Join(dir, e.Name()), at: info.ModTime()}
		if data, err := os.ReadFile(c.dump); err != nil {
			c.what = err.Error()
		} else {
			c.what = describeDump(data)
		}
		found = append(found, c)
	}
	return found
}

// keepStalls has the runwhps the tests start put what they record of
// stalled guests in hangDir too, as most of their containers are gone, logs
// and all, by the end of the run.
func keepStalls() {
	if dir, err := filepath.Abs(hangDir); err == nil && os.MkdirAll(dir, 0o755) == nil {
		os.Setenv("RUNWHP_STALL_DIR", dir)
	}
}

// reportStalls names the records made since start on standard error. A
// stall fails no run by itself: under the matrix's load a guest may well
// wait.
func reportStalls(start time.Time) {
	entries, _ := os.ReadDir(hangDir)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !strings.HasPrefix(e.Name(), "stall-") || info.ModTime().Before(start) {
			continue
		}
		path, _ := filepath.Abs(filepath.Join(hangDir, e.Name()))
		data, _ := os.ReadFile(path)
		line, _, _ := strings.Cut(string(data), "\n")
		fmt.Fprintf(os.Stderr, "e2e: a guest stalled: %s; its record is %s\n", strings.TrimPrefix(line, "[vmm] "), path)
	}
}

// crashDumpDir is where Windows writes the dumps.
func crashDumpDir() string { return filepath.Join(os.Getenv("LOCALAPPDATA"), "CrashDumps") }

// keepCrashDumps copies the dumps of runwhp and the shim that Windows
// wrote since start into hangDir, names each on standard error, and
// returns how many there are. The run has then failed, whatever its tests
// say: in iteration 57's matrix a container's supervisor crashed as its
// guest was torn down, no test looked at it, and the run counted as clean.
func keepCrashDumps(start time.Time) int {
	crashes := crashesSince(crashDumpDir(), start, "runwhp", "containerd-shim-runwhp")
	for _, c := range crashes {
		where := c.dump
		dst, _ := filepath.Abs(filepath.Join(hangDir, "crash-"+filepath.Base(c.dump)))
		if err := errors.Join(os.MkdirAll(hangDir, 0o755), copyFile(c.dump, dst)); err == nil {
			where = dst
		} else {
			fmt.Fprintf(os.Stderr, "e2e: keeping a crash dump: %v\n", err)
		}
		fmt.Fprintf(os.Stderr, "e2e: a process crashed at %s: %s; its dump is %s\n", c.at.Format("15:04:05"), c.what, where)
	}
	return len(crashes)
}

// describeDump says what a minidump is of: the exception, the module it
// came in and the process's command line, as far as the dump has them.
func describeDump(d []byte) (s string) {
	defer func() {
		if recover() != nil { // cut short, as when Windows was still writing it
			s = "a dump that cannot be read"
		}
	}()
	le := binary.LittleEndian
	if string(d[:4]) != "MDMP" {
		return "not a minidump"
	}
	streams := map[uint32][]byte{}
	for i, dir := uint32(0), le.Uint32(d[12:]); i < le.Uint32(d[8:]); i++ {
		e := d[dir+12*i:]
		streams[le.Uint32(e)] = d[le.Uint32(e[8:]):]
	}
	const threadList, moduleList, memoryList, exception = 3, 4, 5, 6
	read := func(addr uint64, n int) []byte {
		list := streams[memoryList]
		for i := range le.Uint32(list) {
			r := list[4+16*i:]
			base, size, at := le.Uint64(r), uint64(le.Uint32(r[8:])), le.Uint32(r[12:])
			if addr >= base && addr-base+uint64(n) <= size {
				return d[uint64(at)+addr-base:][:n]
			}
		}
		return nil
	}
	text := func(b []byte) string {
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = le.Uint16(b[2*i:])
		}
		return windows.UTF16ToString(u)
	}

	var parts []string
	if x := streams[exception]; x != nil {
		addr := le.Uint64(x[24:])
		where := fmt.Sprintf("%#x", addr)
		if mods := streams[moduleList]; mods != nil {
			for i := range le.Uint32(mods) {
				m := mods[4+108*i:]
				if base := le.Uint64(m); addr >= base && addr-base < uint64(le.Uint32(m[8:])) {
					name := d[le.Uint32(m[20:]):]
					where = fmt.Sprintf("%s+%#x", filepath.Base(text(name[4:][:le.Uint32(name)])), addr-base)
				}
			}
		}
		parts = append(parts, fmt.Sprintf("exception %#x at %s", le.Uint32(x[8:]), where))
	}
	// A thread's TEB names the PEB, that the process's parameters, and
	// those its command line.
	if ts := streams[threadList]; ts != nil && le.Uint32(ts) > 0 {
		for i := range le.Uint32(ts) {
			teb := le.Uint64(ts[4+48*i+16:])
			peb := read(teb+0x60, 8)
			if peb == nil {
				continue
			}
			params := read(le.Uint64(peb)+0x20, 8)
			if params == nil {
				continue
			}
			cmd := read(le.Uint64(params)+0x70, 16)
			if cmd == nil {
				continue
			}
			if line := read(le.Uint64(cmd[8:]), int(le.Uint16(cmd))); line != nil {
				parts = append(parts, text(line))
				break
			}
		}
	}
	return strings.Join(parts, ", ")
}

// crashNow, in a process of the test binary's own, ends it with an access
// violation.
func crashNow() {
	windows.NewLazySystemDLL("kernel32.dll").NewProc("RaiseException").Call(0xc0000005, 1, 0, 0)
}

// TestCrashDumpFound crashes a process as the tests' processes are run,
// and finds it as TestMain would find a runwhp.
func TestCrashDumpFound(t *testing.T) {
	const mark = "e2e-crash-on-purpose"
	if os.Getenv("RUNWHP_E2E_CRASH") == "1" {
		crashNow()
		t.Fatal("still here")
	}
	start := time.Now().Add(-time.Second)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashDumpFound$", mark)
	cmd.Env = append(os.Environ(), "RUNWHP_E2E_CRASH=1", "GOTRACEBACK=wer")
	if err := cmd.Run(); err == nil {
		t.Fatal("the process did not crash")
	}
	prefix := strings.ToLower(fmt.Sprintf("%s.%d", filepath.Base(os.Args[0]), cmd.Process.Pid))
	var found []crash
	waitUntil(t, 20*time.Second, "a dump of "+prefix, func() (bool, string) {
		found = crashesSince(crashDumpDir(), start, prefix)
		return len(found) > 0 && strings.Contains(found[0].what, mark), fmt.Sprint(found)
	})
	t.Log(found[0].what)
	if !strings.Contains(found[0].what, "0xc0000005") {
		t.Errorf("the dump says %q", found[0].what)
	}
	os.Remove(found[0].dump)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
