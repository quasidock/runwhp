//go:build windows

package e2e

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Twice a runwhp found Windows's heap corrupt: in iteration 44's matrix,
// an access violation in RtlFreeHeap as it ended, and in iteration 51's,
// a build that ended with STATUS_HEAP_CORRUPTION in a step, which left no
// trace, as Go turns Windows Error Reporting off in each of its programs.
// GOTRACEBACK=wer turns it back on, and Windows then writes a minidump of
// a program that fails so to %LOCALAPPDATA%\CrashDumps, keeping the last
// ten; keepCrashDumps copies those of runwhp and the shim to out/e2e-hangs
// as the tests end.

// enableCrashDumps has the processes the tests start leave a dump should
// they crash, unless GOTRACEBACK is set already.
func enableCrashDumps() {
	if _, ok := os.LookupEnv("GOTRACEBACK"); !ok {
		os.Setenv("GOTRACEBACK", "wer")
	}
}

// keepCrashDumps copies the dumps of runwhp and the shim that Windows
// wrote since start into hangDir, and names each.
func keepCrashDumps(start time.Time) {
	dir := filepath.Join(os.Getenv("LOCALAPPDATA"), "CrashDumps")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if !strings.HasPrefix(name, "runwhp") && !strings.HasPrefix(name, "containerd-shim-runwhp") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(start) {
			continue
		}
		if err := os.MkdirAll(hangDir, 0o755); err != nil {
			return
		}
		dst, _ := filepath.Abs(filepath.Join(hangDir, "crash-"+e.Name()))
		if err := copyFile(filepath.Join(dir, e.Name()), dst); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: a crash dump of %s, not copied: %v\n", e.Name(), err)
			continue
		}
		fmt.Fprintf(os.Stderr, "e2e: a process crashed; its dump is %s\n", dst)
	}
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
