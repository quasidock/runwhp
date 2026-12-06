package buildtrace

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReport(t *testing.T) {
	on := On
	On = true
	defer func() { On = on; steps = nil; begun = time.Time{} }()

	s := Begin("RUN echo 1")
	ctx := With(context.Background(), s)
	if From(ctx) != s {
		t.Fatal("From does not give the step With gave")
	}
	From(ctx).Add("boot", 3*time.Millisecond)
	From(ctx).Add("boot", 2*time.Millisecond)
	end := From(ctx).Span("run")
	end()
	io.Copy(io.Discard, s.Reader(strings.NewReader("abc"), "diff"))
	s.Note("hit", false)
	s.End()
	Begin("COPY a /a").Add("boot", time.Millisecond)

	var b bytes.Buffer
	Report(&b)
	out := b.String()
	for _, want := range []string{"RUN echo 1", "boot=5.0", "run=", "diff first=", "diff bytes=3", "hit=false", "COPY a /a", "total", "boot=6.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestOff(t *testing.T) {
	on := On
	On = false
	defer func() { On = on }()
	s := Begin("x")
	if s != nil {
		t.Fatal("Begin made a record while off")
	}
	s.Add("boot", time.Second) // a nil Step takes every call
	s.Span("run")()
	s.Note("k", 1)
	s.End()
	r := strings.NewReader("abc")
	if s.Reader(r, "diff") != io.Reader(r) {
		t.Error("a nil Step's Reader wraps its reader")
	}
	if From(With(context.Background(), s)) != nil {
		t.Error("From gave a step while off")
	}
}
