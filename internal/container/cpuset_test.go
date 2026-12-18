package container

import (
	"reflect"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestParseCPUList(t *testing.T) {
	for s, want := range map[string][]int{
		"":            nil,
		"3":           {3},
		"0-3,5":       {0, 1, 2, 3, 5},
		"5,2,2,0-1":   {0, 1, 2, 5},
		"7-7":         {7},
		"1,3-4,10-11": {1, 3, 4, 10, 11},
	} {
		got, err := ParseCPUList(s)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v %v", s, got, err)
		}
		if s != "" && s != "5,2,2,0-1" && s != "7-7" && FormatCPUList(got) != s {
			t.Errorf("FormatCPUList(%v) = %q", got, FormatCPUList(got))
		}
	}
	for _, s := range []string{"x", "3-1", "1,", "-1", "1-", "1--2", "a-b", "99999999"} {
		if _, err := ParseCPUList(s); err == nil || err.Error() != "invalid format: "+s {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestCheckCPUSet(t *testing.T) {
	for _, c := range []struct{ cpus, mems, want string }{
		{"", "", ""},
		{"0-15", "0", ""},
		{"0-99", "", "Requested CPUs are not available - requested 0-99, available: 0-15"},
		{"16", "", "Requested CPUs are not available - requested 16, available: 0-15"},
		{"x", "", "Invalid value x for cpuset cpus: invalid format: x"},
		{"3-1", "", "Invalid value 3-1 for cpuset cpus: invalid format: 3-1"},
		{"", "1", "Requested memory nodes are not available - requested 1, available: 0"},
		{"", "y", "Invalid value y for cpuset mems: invalid format: y"},
	} {
		err := CheckCPUSet(c.cpus, c.mems, 16, 1)
		if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
			t.Errorf("%q %q: %v, want %q", c.cpus, c.mems, err, c.want)
		}
	}
}

// A CPU set holds the VM to as many vCPUs as it has CPUs, CPUs staying as
// asked; a narrower set than the VM's vCPUs, given while it runs, is
// init's to hold the container to, and a wider one again lifts it.
func TestCPUSetVCPUs(t *testing.T) {
	c := &Config{CpusetCpus: "2,5"}
	c.SetNanoCPUs(4e9)
	if c.VCPUs() != 2 || c.CPUs != 4 || c.Limits(c.VCPUs()) != (guestspec.Limits{}) {
		t.Errorf("--cpus 4 on 2 CPUs: %+v %+v", c, c.Limits(c.VCPUs()))
	}
	c.SetNanoCPUs(15e8)
	if c.VCPUs() != 2 || c.Limits(2).NanoCPUs != 15e8 || c.Limits(2).CPUs != "" {
		t.Errorf("--cpus 1.5 on 2 CPUs: %+v %+v", c, c.Limits(2))
	}
	c = &Config{CPUs: 4}
	n := c.With(Resources{CpusetCpus: "1"})
	if n.CPUs != 4 || n.VCPUs() != 1 || n.CpusetCpus != "1" || c.CpusetCpus != "" {
		t.Errorf("narrowed: %+v", n)
	}
	if l := n.Limits(4); l.CPUs != "0" || l.NanoCPUs != 0 {
		t.Errorf("narrowed limits in a VM of 4: %+v", l)
	}
	if l := c.With(Resources{CpusetCpus: "0-2"}).Limits(4); l.CPUs != "0-2" {
		t.Errorf("3 of 4: %+v", l)
	}
	// A wider set leaves the vCPUs as they are, and needs no limit.
	w := n.With(Resources{CpusetCpus: "0-7", CpusetMems: "0"})
	if w.VCPUs() != 4 || w.CpusetMems != "0" || w.Limits(4) != (guestspec.Limits{}) {
		t.Errorf("wider: %+v %+v", w, w.Limits(4))
	}
	if err := (Resources{CpusetCpus: "0-7"}).CheckRunning(n, 4, 0); err != nil {
		t.Errorf("wider set while it runs: %v", err)
	}
	if err := (Resources{NanoCPUs: 8e9}).CheckRunning(&Config{CPUs: 4, CpusetCpus: "0-3"}, 4, 0); err != nil {
		t.Errorf("--cpus 8 on 4 CPUs while it runs: %v", err)
	}
}
