package fstrace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuckets(t *testing.T) {
	last := -1
	for _, us := range []int64{-5, 0, 1, 999, 1023, 1024, 1040, 2047, 2048, 5000, 1 << 20, 1 << 40} {
		b := bucket(us)
		if b < last || b >= buckets {
			t.Errorf("bucket(%d) = %d after %d", us, b, last)
		}
		last = b
		if us >= 0 && us < 1<<25 && (low(b) > us || us-low(b) > max(us/64, 1)) {
			t.Errorf("bucket(%d) = %d, which starts at %d", us, b, low(b))
		}
	}
}

func TestDump(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RUNWHP_TRACE_DIR", dir)
	on := On
	On = true
	t.Cleanup(func() { On = on })

	h := New("op test")
	for i := int64(1); i <= 100; i++ {
		h.Add(i * 1000)
	}
	c := NewCount("test records")
	c.Add(7)
	Dump("first")
	Dump("nothing")

	b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d-fs.log", os.Getpid())))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"first", "op test", "100  mean     50us  p50     50us  p90     90us  p99     99us", "test records                         7"} {
		if !strings.Contains(s, want) {
			t.Errorf("log lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "nothing") {
		t.Errorf("an empty dump was written:\n%s", s)
	}
}
