//go:build windows

package hostcheck

import (
	"testing"

	"github.com/quasidock/runwhp/internal/whp"
)

func TestParseState(t *testing.T) {
	for s, want := range map[string]Feature{"1": On, "2": Off, "3": Absent, "4": Unknown, "": Unknown, "none": Absent, "x": Unknown} {
		if got := parseState(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}

func TestVirtual(t *testing.T) {
	for _, c := range []struct {
		maker, product string
		want           bool
	}{
		{"Microsoft Corporation", "Virtual Machine", true},
		{"Microsoft Corporation", "Surface Laptop 5", false},
		{"VMware, Inc.", "VMware20,1", true},
		{"innotek GmbH", "VirtualBox", true},
		{"QEMU", "Standard PC (Q35 + ICH9, 2009)", true},
		{"LENOVO", "20XK", false},
		{"", "", false},
	} {
		if got := virtual(c.maker, c.product); got != c.want {
			t.Errorf("%s %s: %v", c.maker, c.product, got)
		}
	}
}

// TestLook asks this machine: where guests can run, nothing is the matter.
func TestLook(t *testing.T) {
	f := Look()
	t.Logf("%+v", f)
	if !whp.Present() {
		t.Skipf("no Windows hypervisor: %v", Need())
	}
	if err := Need(); err != nil {
		t.Errorf("Need: %v", err)
	}
}

// TestFeature compares the two ways to learn a feature's state.
func TestFeature(t *testing.T) {
	asked := askFeature(FeatureName)
	if asked == Unknown {
		t.Error("WMI did not say whether the feature is on")
	}
	if chosen := chosenFeature(FeatureName); chosen != Unknown && chosen != asked {
		t.Errorf("the registry says %v, WMI %v", chosen, asked)
	}
	if got := chosenFeature("NoSuchFeature"); got != Unknown {
		t.Errorf("a feature there is not is %v", got)
	}
}
