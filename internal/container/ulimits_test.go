package container

import (
	"math"
	"reflect"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestParseUlimits(t *testing.T) {
	got, err := ParseUlimits([]string{"nofile=1024:2048", "core=-1", "nofile=10", "nproc=5:-1"})
	want := []Ulimit{{"core", -1, -1}, {"nofile", 10, 10}, {"nproc", 5, -1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, %v; want %+v", got, err, want)
	}
	// RLIMIT_CORE, RLIMIT_NOFILE and RLIMIT_NPROC.
	const none = math.MaxUint64
	if got, want := Rlimits(got), []guestspec.Rlimit{{Type: 4, Soft: none, Hard: none}, {Type: 7, Soft: 10, Hard: 10}, {Type: 6, Soft: 5, Hard: none}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
	for _, s := range []string{"nofile", "nope=1", "nofile=x", "nofile=3:2", "nofile=1:2:3"} {
		if u, err := ParseUlimits([]string{s}); err == nil {
			t.Errorf("%s: %+v", s, u)
		}
	}
}
