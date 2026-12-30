//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/hostcheck"
)

// TestDaemonTrouble: a daemon that was enabled, and whose task is gone.
func TestDaemonTrouble(t *testing.T) {
	root := t.TempDir()
	if got := daemonTrouble(root); got != "" {
		t.Errorf("never enabled: %s", got)
	}
	if err := os.MkdirAll(daemonDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeDaemonSettings(root, daemonSettings{Tier: tierLogon}); err != nil {
		t.Fatal(err)
	}
	if got := daemonTrouble(root); !strings.Contains(got, daemonTaskName(root)) || !strings.Contains(got, "daemon enable") {
		t.Errorf("its task is gone: %q", got)
	}
}

func TestChecklist(t *testing.T) {
	var b strings.Builder
	c := checklist{w: &b}
	f := hostcheck.Facts{Platform: hostcheck.Off, Firmware: true, SLAT: true}
	c.host(f, hostcheck.Diagnose(f))
	c.store(filepath.Join(t.TempDir(), "not", "made", "yet"))
	if out := b.String(); c.failed != 1 || !strings.Contains(out, "PROBLEM  hypervisor  runwhp needs") || !strings.Contains(out, "ok       store") {
		t.Errorf("exit %d:\n%s", c.failed, out)
	}
}
