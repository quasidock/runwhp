//go:build windows

package main

import (
	"strings"
	"testing"
)

// TestTaskProgram reads a task every Windows has, and ones it has not.
func TestTaskProgram(t *testing.T) {
	const defrag = `\Microsoft\Windows\Defrag\ScheduledDefrag`
	if got, err := taskProgram(defrag); err != nil || !strings.HasSuffix(strings.ToLower(got), `\defrag.exe`) {
		t.Errorf("%s starts %q, %v", defrag, got, err)
	}
	for _, name := range []string{`\runwhp\no such task`, `\no such folder\task`} {
		if got, err := taskProgram(name); got != "" || err != nil {
			t.Errorf("%s starts %q, %v", name, got, err)
		}
	}
}
