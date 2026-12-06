// Package buildtrace times a build's steps and where each one's time goes,
// for RUNWHP_TRACE=build: a record for each step, phases added to it through
// the context, and a table printed as the build ends. Off, each call costs
// a load and a branch.
package buildtrace

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// On is whether RUNWHP_TRACE names build.
var On = slices.Contains(strings.Split(os.Getenv("RUNWHP_TRACE"), ","), "build")

// Step is one step's record. A nil Step takes every call and notes nothing.
type Step struct {
	name       string
	start, end time.Time
	mu         sync.Mutex
	phases     []phase
	notes      []string
}

type phase struct {
	name string
	d    time.Duration
}

var (
	mu    sync.Mutex
	steps []*Step
	begun time.Time
)

// Begin starts the record of the step name, or returns nil when off.
func Begin(name string) *Step {
	if !On {
		return nil
	}
	s := &Step{name: name, start: time.Now()}
	mu.Lock()
	if begun.IsZero() {
		begun = s.start
	}
	steps = append(steps, s)
	mu.Unlock()
	return s
}

// End notes the step's end.
func (s *Step) End() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.end = time.Now()
	s.mu.Unlock()
}

// Span starts the phase name, and returns what ends it. Phases of one name
// add up.
func (s *Step) Span(name string) func() {
	if s == nil {
		return func() {}
	}
	start := time.Now()
	return func() { s.Add(name, time.Since(start)) }
}

// Add adds d to the phase name.
func (s *Step) Add(name string, d time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.phases {
		if s.phases[i].name == name {
			s.phases[i].d += d
			return
		}
	}
	s.phases = append(s.phases, phase{name, d})
}

// Note keeps a remark on the step, as k=v.
func (s *Step) Note(k string, v any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.notes = append(s.notes, fmt.Sprintf("%s=%v", k, v))
	s.mu.Unlock()
}

type key struct{}

// With is ctx carrying s.
func With(ctx context.Context, s *Step) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, s)
}

// From is the step ctx carries, or nil.
func From(ctx context.Context) *Step {
	if !On {
		return nil
	}
	s, _ := ctx.Value(key{}).(*Step)
	return s
}

// Reader counts the time its reads wait, as phase name: what a stream's
// producer keeps its consumer waiting.
func (s *Step) Reader(r io.Reader, name string) io.Reader {
	if s == nil {
		return r
	}
	return &waitReader{r: r, s: s, name: name}
}

type waitReader struct {
	r     io.Reader
	s     *Step
	name  string
	first bool
	n     int64
}

func (w *waitReader) Read(p []byte) (int, error) {
	start := time.Now()
	n, err := w.r.Read(p)
	d := time.Since(start)
	if !w.first && n > 0 {
		w.first = true
		w.s.Add(w.name+" first", d)
	}
	w.s.Add(w.name, d)
	w.n += int64(n)
	if err != nil {
		w.s.Note(w.name+" bytes", w.n)
		w.n = 0
	}
	return n, err
}

// Report prints each step's record, in the order they began, and the
// phases' totals.
func Report(w io.Writer) {
	if !On {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	var total []phase
	for _, s := range steps {
		s.mu.Lock()
		end := s.end
		if end.IsZero() {
			end = time.Now()
		}
		var b strings.Builder
		fmt.Fprintf(&b, "[build] %9s %8s  %-28.28s", ms(s.start.Sub(begun)), ms(end.Sub(s.start)), s.name)
		for _, p := range s.phases {
			fmt.Fprintf(&b, " %s=%s", p.name, ms(p.d))
			i := slices.IndexFunc(total, func(t phase) bool { return t.name == p.name })
			if i < 0 {
				total = append(total, phase{p.name, 0})
				i = len(total) - 1
			}
			total[i].d += p.d
		}
		for _, n := range s.notes {
			b.WriteString(" " + n)
		}
		s.mu.Unlock()
		fmt.Fprintln(w, b.String())
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[build] %9s %8s  %-28s", "", ms(time.Since(begun)), "total")
	for _, t := range total {
		fmt.Fprintf(&b, " %s=%s", t.name, ms(t.d))
	}
	fmt.Fprintln(w, b.String())
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%.1f", float64(d)/float64(time.Millisecond))
}
