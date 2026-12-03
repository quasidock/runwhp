//go:build windows

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// capabilities are Linux's, without CAP_, as --cap-add names them.
var capabilities = strings.Fields(`
	AUDIT_CONTROL AUDIT_READ AUDIT_WRITE BLOCK_SUSPEND BPF CHECKPOINT_RESTORE CHOWN DAC_OVERRIDE DAC_READ_SEARCH
	FOWNER FSETID IPC_LOCK IPC_OWNER KILL LEASE LINUX_IMMUTABLE MAC_ADMIN MAC_OVERRIDE MKNOD NET_ADMIN
	NET_BIND_SERVICE NET_BROADCAST NET_RAW PERFMON SETFCAP SETGID SETPCAP SETUID SYSLOG SYS_ADMIN SYS_BOOT
	SYS_CHROOT SYS_MODULE SYS_NICE SYS_PACCT SYS_PTRACE SYS_RAWIO SYS_RESOURCE SYS_TIME SYS_TTY_CONFIG WAKE_ALARM`)

// parseCapAdd checks --cap-add's capabilities, and returns them as Docker
// keeps them: upper case, with CAP_, sorted, each once. A container has
// every capability but CAP_SYS_BOOT already, its VM being its own, so they
// are recorded for inspect alone; CAP_SYS_BOOT, with which it could end the
// VM under runwhp, is refused, and not among ALL, as --privileged has none.
func parseCapAdd(names []string) ([]string, error) {
	var out []string
	for _, name := range names {
		c := strings.TrimPrefix(strings.ToUpper(name), "CAP_")
		switch {
		case c == "ALL":
			out = append(out, c)
			continue
		case c == "SYS_BOOT":
			return nil, errors.New("--cap-add SYS_BOOT is not supported: the container could end its VM under runwhp")
		case !slices.Contains(capabilities, c):
			return nil, fmt.Errorf(`invalid --cap-add: unknown capability: "CAP_%s"`, c)
		}
		out = append(out, "CAP_"+c)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
