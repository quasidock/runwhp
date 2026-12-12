package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseOutputs(t *testing.T) {
	for _, c := range []struct {
		flags   []string
		console bool
		want    []buildOutput
		err     string
	}{
		{flags: []string{"out"}, want: []buildOutput{{kind: "local", dest: "out"}}},
		{flags: []string{"-"}, want: []buildOutput{{kind: "tar"}}},
		{flags: []string{"type=local,dest=d"}, want: []buildOutput{{kind: "local", dest: "d"}}},
		{flags: []string{"type=tar,dest=x.tar", "type=tar", "type=tar,dest=-"}, want: []buildOutput{{kind: "tar", dest: "x.tar"}, {kind: "tar"}, {kind: "tar"}}},
		{flags: []string{"dest=d"}, want: []buildOutput{{kind: "local", dest: "d"}}},
		{flags: []string{"type=docker", "type=image,name=x"}, want: []buildOutput{{kind: "image"}, {kind: "image"}}},
		{flags: []string{"type=local"}, err: "dest is required for local exporter"},
		{flags: []string{"-"}, console: true, err: "dest file is required for tar exporter. refusing to write to console"},
		{flags: []string{"type=tar,dest=f"}, console: true, want: []buildOutput{{kind: "tar", dest: "f"}}},
		{flags: []string{"type=foo"}, err: `exporter "foo" could not be found`},
		{flags: []string{"type=oci,dest=x"}, err: "not supported"},
	} {
		got, err := parseOutputs(c.flags, c.console)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: %v, want %q", c.flags, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %+v %v, want %+v", c.flags, got, err, c.want)
		}
	}
	if !recordsImage(nil) || recordsImage([]buildOutput{{kind: "local"}}) || !recordsImage([]buildOutput{{kind: "tar"}, {kind: "image"}}) {
		t.Error("recordsImage")
	}
	for in, want := range map[string]string{"./a/b": "a/b", "/a": "a", ".": "", "./": "", "a/../b": "b"} {
		if got := exportName(in); got != want {
			t.Errorf("exportName(%q) = %q, want %q", in, got, want)
		}
	}
	for n, want := range map[int64]string{160: "160B", 1210: "1.21kB", 3_400_000: "3.40MB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
