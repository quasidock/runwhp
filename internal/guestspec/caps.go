package guestspec

import (
	"fmt"
	"slices"
	"strings"
)

// Caps is a set of Linux capabilities, one bit for each, by its number.
type Caps uint64

// capNames are Linux's capabilities, without CAP_, each at its number.
var capNames = strings.Fields(`
	CHOWN DAC_OVERRIDE DAC_READ_SEARCH FOWNER FSETID KILL SETGID SETUID SETPCAP LINUX_IMMUTABLE
	NET_BIND_SERVICE NET_BROADCAST NET_ADMIN NET_RAW IPC_LOCK IPC_OWNER SYS_MODULE SYS_RAWIO SYS_CHROOT SYS_PTRACE
	SYS_PACCT SYS_ADMIN SYS_BOOT SYS_NICE SYS_RESOURCE SYS_TIME SYS_TTY_CONFIG MKNOD LEASE AUDIT_WRITE
	AUDIT_CONTROL SETFCAP MAC_OVERRIDE MAC_ADMIN SYSLOG WAKE_ALARM BLOCK_SUSPEND AUDIT_READ PERFMON BPF
	CHECKPOINT_RESTORE`)

// AllCaps are the capabilities a container can have: every one. With
// CAP_SYS_BOOT, a reboot ends the container's PID 1, as in Docker, and not
// its VM: the container's PID namespace is not the guest's.
var AllCaps = Caps(1<<len(capNames) - 1)

// DefaultCaps are those Docker gives a container that asks for nothing.
var DefaultCaps = capSet("CHOWN", "DAC_OVERRIDE", "FSETID", "FOWNER", "MKNOD", "NET_RAW", "SETGID", "SETUID",
	"SETFCAP", "SETPCAP", "NET_BIND_SERVICE", "SYS_CHROOT", "KILL", "AUDIT_WRITE")

func capSet(names ...string) Caps {
	var c Caps
	for _, n := range names {
		if i := slices.Index(capNames, n); i >= 0 {
			c |= 1 << i
		}
	}
	return c
}

// capAll stands for every capability, in what a container asks for.
const capAll = "ALL"

// ParseCaps checks the capabilities names, given in any case and with CAP_
// or without, and returns them as Docker keeps them: upper case, with CAP_,
// sorted, each once. ALL stays as it is.
func ParseCaps(names []string) ([]string, error) {
	var out []string
	for _, name := range names {
		c := strings.TrimPrefix(strings.ToUpper(name), "CAP_")
		switch {
		case c == capAll:
			out = append(out, c)
			continue
		case !slices.Contains(capNames, c):
			return nil, fmt.Errorf(`unknown capability: "CAP_%s"`, c)
		}
		out = append(out, "CAP_"+c)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// NamedCaps are the capabilities names, as ParseCaps returns them, leaving
// out ALL and any it does not know.
func NamedCaps(names []string) Caps {
	var c Caps
	for _, n := range names {
		c |= capSet(strings.TrimPrefix(n, "CAP_"))
	}
	return c
}

// Names are the capabilities' names, with CAP_, in the kernel's order.
func (c Caps) Names() []string {
	var out []string
	for i, n := range capNames {
		if c>>i&1 != 0 {
			out = append(out, "CAP_"+n)
		}
	}
	return out
}

// ContainerCaps are the capabilities of a container that asked for add and
// drop, as ParseCaps returns them, combined as Docker does: what is added
// wins over what is dropped, unless ALL is added.
func ContainerCaps(add, drop []string) Caps {
	switch {
	case slices.Contains(add, capAll):
		return AllCaps &^ NamedCaps(drop)
	case slices.Contains(drop, capAll):
		return NamedCaps(add) & AllCaps
	}
	return (DefaultCaps&^NamedCaps(drop) | NamedCaps(add)) & AllCaps
}

// DefaultMaskedPaths and DefaultReadonlyPaths are what Docker hides from a
// container and makes read-only for it: files with which its root, whatever
// its capabilities, could change the kernel or have it run a program with
// every one, as kernel.core_pattern does.
var (
	DefaultMaskedPaths = []string{
		"/proc/acpi", "/proc/asound", "/proc/interrupts", "/proc/kcore", "/proc/keys", "/proc/latency_stats",
		"/proc/sched_debug", "/proc/scsi", "/proc/timer_list", "/proc/timer_stats",
		"/sys/devices/virtual/powercap", "/sys/firmware",
	}
	DefaultReadonlyPaths = []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}
)
