//go:build windows

package procexit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestExit runs this test binary again to end with Exit, and finds its
// code, and what it wrote before, as os.Exit would leave them.
func TestExit(t *testing.T) {
	if os.Getenv("PROCEXIT_CHILD") == "1" {
		fmt.Fprint(os.Stdout, strings.Repeat("x", 1<<16)+"end\n")
		fmt.Fprint(os.Stderr, "err\n")
		defer fmt.Println("deferred") // as with os.Exit, never run
		Exit(7)
		return
	}
	for range 5 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestExit$")
		cmd.Env = append(os.Environ(), "PROCEXIT_CHILD=1")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 7 {
			t.Fatalf("child: %v, want exit 7", err)
		}
		if want := strings.Repeat("x", 1<<16) + "end\n"; string(out) != want || stderr.String() != "err\n" {
			t.Fatalf("child wrote %d bytes ending %q, stderr %q", len(out), out[max(0, len(out)-10):], stderr.String())
		}
	}
}
