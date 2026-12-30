//go:build windows

package hostcheck

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/quasidock/runwhp/internal/whp"
)

// Need returns nil if this machine can run guests, or else a *Problem. It
// costs a call into the hypervisor's API; only finding the cause takes
// long, up to a few seconds.
func Need() error {
	if whp.Present() && !arm64() && pretend == "" {
		return nil
	}
	return problem(Look())
}

// pretend, set by the linker in a build the end-to-end tests make, has this
// machine be one whose feature is off.
var pretend string

// Explain is why a partition could not be made, if the machine says of
// itself why, or else err.
func Explain(err error) error {
	f := Look()
	if f.Platform == Off || f.Platform == Absent {
		f.Usable = false // what WHvGetCapability says is not all of it
	}
	if p := problem(f); p != nil {
		return p
	}
	return err
}

// problem is Diagnose's, as an error that is nil if there is none.
func problem(f Facts) error {
	if p := Diagnose(f); p != nil {
		return p
	}
	return nil
}

// Look asks Windows about the machine, which may take a few seconds.
func Look() Facts {
	f := Facts{Usable: whp.Present(), Arm64: arm64(), Firmware: processorHas(pfVirtFirmwareEnabled), SLAT: processorHas(pfSLAT)}
	f.Platform = feature(FeatureName)
	f.RestartPending = restartPending()
	f.Machine, f.VM = machine()
	if pretend != "" {
		f.Usable, f.Platform = false, Off
	}
	return f
}

const (
	pfSLAT                = 20 // PF_SECOND_LEVEL_ADDRESS_TRANSLATION
	pfVirtFirmwareEnabled = 21 // PF_VIRT_FIRMWARE_ENABLED
)

func processorHas(feature uint32) bool { return windows.IsProcessorFeaturePresent(feature) }

// IsArm64 reports whether Windows is Arm64's, which runwhp does not run on.
func IsArm64() bool { return arm64() }

// arm64 reports whether Windows is Arm64's.
func arm64() bool {
	var process, native uint16
	const imageFileMachineARM64 = 0xaa64
	return windows.IsWow64Process2(windows.CurrentProcess(), &process, &native) == nil && native == imageFileMachineARM64
}

const servicing = `SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing`

// feature is the state of the optional feature called name. DISM tells an
// administrator alone. The registry has the choice last made, for features
// that can be chosen, which takes no time to read, and WMI tells everyone,
// but takes seconds.
func feature(name string) Feature {
	if f := chosenFeature(name); f != Unknown {
		return f
	}
	return askFeature(name)
}

func chosenFeature(name string) Feature {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, servicing+`\Notifications\OptionalFeatures\`+name, registry.QUERY_VALUE)
	if err != nil {
		return Unknown
	}
	defer k.Close()
	switch v, _, err := k.GetIntegerValue("Selection"); {
	case err != nil:
		return Unknown
	case v == 1:
		return On
	case v == 0:
		return Off
	}
	return Unknown
}

func askFeature(name string) Feature {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference='Stop'; $f = Get-CimInstance -Query \"SELECT InstallState FROM Win32_OptionalFeature WHERE Name='"+name+"'\"; if ($f) { $f.InstallState } else { 'none' }")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	if err != nil {
		return Unknown
	}
	return parseState(strings.TrimSpace(string(out)))
}

// parseState reads Win32_OptionalFeature's InstallState.
func parseState(s string) Feature {
	if s == "none" {
		return Absent
	}
	switch n, _ := strconv.Atoi(s); n {
	case 1:
		return On
	case 2:
		return Off
	case 3:
		return Absent
	}
	return Unknown
}

// restartPending reports whether Windows's servicing waits for a restart.
func restartPending() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, servicing+`\RebootPending`, registry.QUERY_VALUE)
	if err == nil {
		k.Close()
	}
	return err == nil || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// machine is the maker's name for the machine, and whether it is virtual.
func machine() (string, bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer k.Close()
	maker, _, _ := k.GetStringValue("SystemManufacturer")
	product, _, _ := k.GetStringValue("SystemProductName")
	return strings.TrimSpace(maker + " " + product), virtual(maker, product)
}

// virtual tells a virtual machine by its maker's names for it.
func virtual(maker, product string) bool {
	if strings.EqualFold(maker, "Microsoft Corporation") && strings.EqualFold(product, "Virtual Machine") {
		return true // Hyper-V's, Azure's among them; Surfaces have other products
	}
	both := strings.ToLower(maker + " " + product)
	for _, s := range []string{"vmware", "virtualbox", "innotek", "qemu", "kvm", "xen", "parallels", "bochs", "bhyve", "amazon ec2", "google compute"} {
		if strings.Contains(both, s) {
			return true
		}
	}
	return false
}
