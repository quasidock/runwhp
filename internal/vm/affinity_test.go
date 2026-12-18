package vm

import (
	"reflect"
	"strings"
	"testing"
)

func TestAffinities(t *testing.T) {
	one := []int{16}
	if a, err := affinities(nil, one, 4); a != nil || err != nil {
		t.Errorf("no set: %v %v", a, err)
	}
	// Each vCPU may run on any CPU of the set.
	a, err := affinities([]int{2, 5}, one, 3)
	want := []groupAffinity{{Mask: 0x24}, {Mask: 0x24}, {Mask: 0x24}}
	if err != nil || !reflect.DeepEqual(a, want) {
		t.Errorf("2,5: %+v %v", a, err)
	}
	// Two groups of 4: CPU 5 is group 1's second; the vCPUs take turns.
	a, err = affinities([]int{1, 5, 6}, []int{4, 4}, 4)
	want = []groupAffinity{{Mask: 0x2}, {Mask: 0x6, Group: 1}, {Mask: 0x6, Group: 1}, {Mask: 0x2}}
	if err != nil || !reflect.DeepEqual(a, want) {
		t.Errorf("two groups: %+v %v", a, err)
	}
	for _, set := range [][]int{{16}, {-1}, {0, 99}} {
		if _, err := affinities(set, one, 1); err == nil || !strings.Contains(err.Error(), "the host has no CPU") {
			t.Errorf("%v: %v", set, err)
		}
	}
}
