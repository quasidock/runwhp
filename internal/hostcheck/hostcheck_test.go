package hostcheck

import (
	"strings"
	"testing"
)

func TestDiagnose(t *testing.T) {
	good := Facts{Platform: On, Firmware: true, SLAT: true}
	with := func(f func(*Facts)) Facts { g := good; f(&g); return g }
	for name, c := range map[string]struct {
		f     Facts
		cause Cause
		says  string
	}{
		"usable":                {with(func(f *Facts) { f.Usable = true }), None, ""},
		"usable, feature off":   {with(func(f *Facts) { f.Usable, f.Platform = true, Off }), None, ""},
		"usable, restart due":   {with(func(f *Facts) { f.Usable, f.RestartPending = true, true }), None, ""},
		"arm64":                 {with(func(f *Facts) { f.Usable, f.Arm64 = true, true }), Arm64, "Arm"},
		"off":                   {with(func(f *Facts) { f.Platform = Off }), FeatureOff, "check --enable"},
		"off, and firmware":     {with(func(f *Facts) { f.Platform, f.Firmware = Off, false }), FeatureOff, "UEFI"},
		"off, in a VM":          {with(func(f *Facts) { f.Platform, f.Firmware, f.VM = Off, false, true }), FeatureOff, "optional feature"},
		"off, restart due":      {with(func(f *Facts) { f.Platform, f.RestartPending = Off, true }), RestartPending, "Restart"},
		"on, restart due":       {with(func(f *Facts) { f.RestartPending = true }), RestartPending, "Restart"},
		"absent":                {with(func(f *Facts) { f.Platform = Absent }), FeatureAbsent, "does not have"},
		"in a VM":               {with(func(f *Facts) { f.VM, f.Firmware, f.Machine = true, false, "VMware20,1" }), NotNested, "VMware20,1"},
		"firmware":              {with(func(f *Facts) { f.Firmware = false }), FirmwareOff, "SVM"},
		"slat":                  {with(func(f *Facts) { f.SLAT = false }), FirmwareOff, "Another computer"},
		"not started":           {good, NotStarted, "hypervisorlaunchtype"},
		"Windows does not tell": {with(func(f *Facts) { f.Platform = Unknown }), Undetermined, "check --enable"},
	} {
		p := Diagnose(c.f)
		if p == nil {
			if c.cause != None {
				t.Errorf("%s: no problem found", name)
			}
			continue
		}
		if p.Cause != c.cause || !strings.Contains(p.Error(), c.says) {
			t.Errorf("%s: cause %d, want %d with %q:\n%v", name, p.Cause, c.cause, c.says, p)
		}
		if p.CanEnable() != (c.cause == FeatureOff) {
			t.Errorf("%s: CanEnable %v", name, p.CanEnable())
		}
		if strings.Contains(p.Error(), "UEFI") && c.f.VM {
			t.Errorf("%s: a virtual machine is told of firmware settings", name)
		}
	}
	if (*Problem)(nil).CanEnable() {
		t.Error("no problem can be enabled away")
	}
}
