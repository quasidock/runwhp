package nettrace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSample(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RUNWHP_TRACE_DIR", dir)
	on := On
	On = true
	t.Cleanup(func() {
		On = on
		mu.Lock()
		if out != nil {
			out.Close()
			out = nil
		}
		mu.Unlock()
	})

	var n atomic.Int64
	stop := Sample(func() []string { return []string{fmt.Sprintf("frames %d", n.Add(1))} })
	stop()

	b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d-net.log", os.Getpid())))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "end frames 1") {
		t.Errorf("log = %q, want the final sample", b)
	}
}

func TestMax(t *testing.T) {
	var m atomic.Int64
	for _, v := range []int64{3, 1, 7, 5} {
		Max(&m, v)
	}
	if m.Load() != 7 {
		t.Errorf("max = %d, want 7", m.Load())
	}
}

func TestOff(t *testing.T) {
	on := On
	On = false
	t.Cleanup(func() { On = on })
	called := false
	Sample(func() []string { called = true; return nil })()
	if called {
		t.Error("Sample sampled with the trace off")
	}
}
