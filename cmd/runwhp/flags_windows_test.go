//go:build windows

package main

import (
	"flag"
	"slices"
	"testing"
)

func TestShortGroups(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	var a, q, d, i, tt, it bool
	var n int
	var f, format listFlag
	fs.BoolVar(&a, "a", false, "")
	fs.BoolVar(&q, "q", false, "")
	fs.BoolVar(&d, "d", false, "")
	fs.BoolVar(&i, "i", false, "")
	fs.BoolVar(&tt, "t", false, "")
	fs.BoolVar(&it, "it", false, "")
	fs.IntVar(&n, "n", 0, "")
	fs.Var(&f, "f", "")
	fs.Var(&format, "format", "")
	for _, c := range []struct{ in, want []string }{
		{[]string{"-aq"}, []string{"-a", "-q"}},
		{[]string{"-dit", "alpine", "-aq"}, []string{"-d", "-i", "-t", "alpine", "-aq"}},
		{[]string{"-it"}, []string{"-it"}},
		{[]string{"-n3", "-a"}, []string{"-n", "3", "-a"}},
		{[]string{"-qf", "name=x", "-a"}, []string{"-q", "-f", "name=x", "-a"}},
		{[]string{"-f", "-aq", "-q"}, []string{"-f", "-aq", "-q"}}, // -aq is -f's value
		{[]string{"--format", "{{.ID}}", "-aq"}, []string{"--format", "{{.ID}}", "-a", "-q"}},
		{[]string{"-format={{.ID}}", "-qa"}, []string{"-format={{.ID}}", "-q", "-a"}},
		{[]string{"-ax"}, []string{"-ax"}}, // x is no flag: Parse refuses it
		{[]string{"--", "-aq"}, []string{"--", "-aq"}},
		{[]string{"-", "-aq"}, []string{"-", "-aq"}},
	} {
		if got := shortGroups(fs, c.in); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
	if err := parseFlags(fs, []string{"-aqn", "7", "x"}); err != nil || !a || !q || n != 7 || fs.Arg(0) != "x" {
		t.Errorf("-aqn 7 x: %v %v %v %d %q", err, a, q, n, fs.Args())
	}
	if parseFlags(fs, []string{"-ax"}) == nil {
		t.Error("-ax taken")
	}
}
