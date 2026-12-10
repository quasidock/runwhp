//go:build windows

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMemoryPluggedStress is TestMemoryPlugged's fill under load, to
// reproduce a kill that comes now and then at 16 vCPUs: in each of R
// rounds, K new containers of 4 GiB, whose guests boot on 256 MiB, fill 2
// GiB of tmpfs at once, beside H containers keeping 16 vCPUs each busy. It
// runs only when RUNWHP_E2E_STRESS is set, to "1" or to "K,H,R", and
// reports how many fills failed, with what each one's log said of its
// memory: the fillers run with --debug, which logs it, unless
// RUNWHP_E2E_STRESS_DEBUG is 0, as --debug's console output slows the
// guests.
func TestMemoryPluggedStress(t *testing.T) {
	spec := os.Getenv("RUNWHP_E2E_STRESS")
	if spec == "" {
		t.Skip("RUNWHP_E2E_STRESS is not set")
	}
	if otherKernel() {
		t.Skip("a guest on another kernel boots with all its memory")
	}
	runwhp(t)
	k, h, rounds := 2, 2, 10
	if spec != "1" {
		if _, err := fmt.Sscanf(spec, "%d,%d,%d", &k, &h, &rounds); err != nil {
			t.Fatalf("RUNWHP_E2E_STRESS=%q: want K,H,R", spec)
		}
	}
	cpus := "16"
	if c := os.Getenv("RUNWHP_E2E_STRESS_CPUS"); c != "" {
		cpus = c
	}
	debug := []string{"--debug"}
	if os.Getenv("RUNWHP_E2E_STRESS_DEBUG") == "0" {
		debug = nil
	}
	for range h {
		name := newName(t)
		if r := cli(t, "run", "-d", "--name", name, "--cpus", cpus, alpine, "sh", "-c",
			"for i in $(seq "+cpus+"); do yes >/dev/null & done; wait"); r.code != 0 {
			t.Fatalf("starting a busy container: %+v", r)
		}
	}
	failed, fills := 0, 0
	for round := range rounds {
		names := make([]string, k)
		for i := range names {
			names[i] = newName(t)
			// SYSLOG lets the test read the kernel's log after a kill.
			args := append(append([]string{"run", "-d"}, debug...), "--name", names[i], "--cap-add", "SYSLOG", "--cpus", cpus, "-m", "4g", "--tmpfs", "/t:size=3g", alpine, "sleep", "600")
			if r := cli(t, args...); r.code != 0 {
				// runwhp logs its goroutines into it: kept whole.
				all := diagLogAll(t, names[i])
				kept := filepath.Join(hangDir, names[i]+"-runwhp.log")
				os.MkdirAll(hangDir, 0o755)
				os.WriteFile(kept, []byte(all), 0o644)
				log := strings.Split(strings.TrimSpace(all), "\n")
				t.Fatalf("round %d: starting a container: %+v\nrunwhp.log, kept in %s, begins:\n%s", round, r, kept, strings.Join(log[:min(len(log), 120)], "\n"))
			}
		}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, name := range names {
			wg.Go(func() {
				r := cli(t, "exec", name, "sh", "-c", "head -c 2147483648 /dev/zero >/t/f")
				mu.Lock()
				defer mu.Unlock()
				fills++
				if r.code == 0 {
					return
				}
				failed++
				t.Logf("round %d, %s: filling 2 GiB: %+v\n%s", round, name, r, oomEvidence(t, name))
			})
		}
		wg.Wait()
		for _, name := range names {
			cli(t, "delete", "-f", name)
		}
		t.Logf("round %d: %d of %d fills failed so far", round, failed, fills)
	}
	t.Logf("%d of %d fills failed (%s%%), %d at once beside %d busy containers at %s vCPUs",
		failed, fills, strconv.FormatFloat(100*float64(failed)/float64(max(fills, 1)), 'f', 0, 64), k, h, cpus)
	if failed > 0 {
		t.Errorf("%d of %d fills failed", failed, fills)
	}
}

// oomEvidence is what the container's runwhp.log says of a kill: runwhp
// writes, a moment after it, the guest's report with the notes that led to
// it and the console's tail, which oomEvidence waits for; failing that, the
// log's end.
func oomEvidence(t *testing.T, name string) string {
	var log string
	for range 30 {
		log = diagLogAll(t, name)
		if i := strings.Index(log, "an OOM kill in the guest"); i >= 0 {
			time.Sleep(200 * time.Millisecond) // the tail follows the line
			log = diagLogAll(t, name)
			i = strings.LastIndex(log[:strings.Index(log, "an OOM kill in the guest")], "\n") + 1
			lines := strings.Split(log[i:], "\n")
			return strings.Join(lines[:min(len(lines), 150)], "\n")
		}
		time.Sleep(100 * time.Millisecond)
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	guest := cli(t, "exec", name, "sh", "-c", "cat /sys/fs/cgroup/memory.events; dmesg | tail -n 80")
	return "no OOM report; runwhp.log ends:\n" + strings.Join(lines[max(0, len(lines)-40):], "\n") +
		"\nstate: " + strings.TrimSpace(cli(t, "state", name).stdout) +
		fmt.Sprintf("\nthe guest's memory.events and kernel log (%d):\n%s%s", guest.code, guest.stdout, guest.stderr)
}

// diagLogAll is the whole of the container's runwhp.log.
func diagLogAll(t *testing.T, name string) string {
	var st struct{ Bundle string }
	if err := json.Unmarshal([]byte(cli(t, "state", name).stdout), &st); err != nil || st.Bundle == "" {
		return ""
	}
	b, _ := os.ReadFile(filepath.Join(st.Bundle, "runwhp.log"))
	return string(b)
}
