//go:build windows

package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/quasidock/runwhp/internal/hostcheck"
)

func TestTaskCommand(t *testing.T) {
	const exe = `C:\Tools & Co\runwhp.exe`
	doc := daemonTaskXML(tierLogon, "S-1-5-21-1-2-3-1002", exe, `E:\a store`)[2:]
	u := make([]uint16, len(doc)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(doc[2*i:])
	}
	if got := taskCommand([]byte(string(utf16.Decode(u)))); got != exe {
		t.Errorf("the task starts %q, want %q", got, exe)
	}
	if got := taskCommand([]byte("ERROR: no such task")); got != "" {
		t.Errorf("no task starts %q", got)
	}
}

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
