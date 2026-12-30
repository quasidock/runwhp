// Package hostcheck says whether this machine can run runwhp's guests, and
// if not, why, and what to do about it.
package hostcheck

import (
	"fmt"
	"strings"
)

// Feature is the state of an optional feature of Windows.
type Feature int

const (
	Unknown Feature = iota // Windows did not say
	Absent                 // this Windows has no such feature
	Off
	On
)

func (f Feature) String() string {
	return [...]string{"unknown", "not in this Windows", "off", "on"}[f]
}

// Facts are what the machine says of itself.
type Facts struct {
	Usable         bool    // the Windows Hypervisor Platform answers, with a hypervisor
	Arm64          bool    // Windows is Arm64's, and runs runwhp emulated
	Platform       Feature // the optional feature HypervisorPlatform
	RestartPending bool    // Windows waits for a restart to finish a change
	Firmware       bool    // the firmware has the processor's virtualization on
	SLAT           bool    // the processor has second-level address translation
	Machine        string  // the maker's name for the machine
	VM             bool    // Windows itself runs in a virtual machine
}

// Cause is why a machine cannot run runwhp's guests.
type Cause int

const (
	None Cause = iota
	Arm64
	FeatureAbsent
	FeatureOff
	RestartPending
	NotNested
	FirmwareOff
	NotStarted
	Undetermined
)

// Problem is a cause, and what to say of it. It is an error.
type Problem struct {
	Cause Cause
	What  string // what is the matter
	Do    string // what to do about it
}

func (p *Problem) Error() string {
	return p.What + "\n" + p.Do
}

// CanEnable reports whether turning the feature on is what is needed.
func (p *Problem) CanEnable() bool { return p != nil && p.Cause == FeatureOff }

// FeatureName is what Windows calls the feature runwhp needs.
const FeatureName = "HypervisorPlatform"

const (
	byHand  = "dism /online /enable-feature /featurename:" + FeatureName + " /all"
	enable  = "Turn it on with 'runwhp check --enable', which asks for an administrator's consent, or run this as an administrator:\n  " + byHand + "\nand then restart Windows."
	noVirt  = "The processor's virtualization is off in this computer's firmware."
	setVirt = "Turn on Intel VT-x, or AMD-V, which some firmware calls SVM, in the computer's UEFI or BIOS settings."
)

// Diagnose finds why a machine cannot run runwhp's guests, or returns nil if
// it can.
func Diagnose(f Facts) *Problem {
	switch {
	case f.Arm64:
		return &Problem{Arm64, "runwhp runs on x64 Windows, and this is Windows for Arm.", "There is no runwhp for it yet."}
	case f.Usable:
		return nil
	}
	const needs = "runwhp needs the Windows Hypervisor Platform, "
	switch {
	case f.RestartPending && f.Platform != Off:
		return &Problem{RestartPending, needs + "which starts working once Windows has restarted.", "Restart Windows, and try again."}
	case f.RestartPending:
		// Windows may count a feature just turned on as off until then.
		return &Problem{RestartPending, needs + "which is off, or was turned on since Windows last started.", "Restart Windows, and try again; 'runwhp check' says then what is missing."}
	case f.Platform == Absent:
		return &Problem{FeatureAbsent, needs + "which this Windows does not have.", "Windows 10 and 11, Home among them, and Windows Server from 2019 on have it."}
	case f.Platform == Off:
		p := &Problem{FeatureOff, needs + "an optional feature of Windows that is off.", enable}
		if !f.VM && !f.Firmware {
			p.What += "\n" + noVirt
			p.Do += "\n" + setVirt
		}
		return p
	case f.VM:
		return &Problem{NotNested, fmt.Sprintf("runwhp needs a hypervisor, and this Windows runs in a virtual machine (%s) that has none to give.", strings.TrimSpace(f.Machine)),
			"Turn on nested virtualization for the virtual machine, where it runs."}
	case !f.Firmware:
		return &Problem{FirmwareOff, "runwhp needs a hypervisor, and Windows could not start its own. " + noVirt, setVirt}
	case !f.SLAT:
		return &Problem{FirmwareOff, "runwhp needs a hypervisor, and this processor lacks what Windows's own needs, second-level address translation.", "Another computer is needed."}
	case f.Platform == On:
		return &Problem{NotStarted, "runwhp needs a hypervisor, and Windows did not start its own, though the Windows Hypervisor Platform is on.",
			"Run this as an administrator, and then restart Windows:\n  bcdedit /set hypervisorlaunchtype auto"}
	}
	return &Problem{Undetermined, needs + "which does not answer, and Windows does not say whether it is on.", enable}
}
