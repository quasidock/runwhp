package dockerapi

import "strings"

// TestcontainersHost is the name Testcontainers' exposeHostPorts gives
// containers for the host, with the address of its SSH container, which
// forwards the host's ports.
const TestcontainersHost = "host.testcontainers.internal"

// ExtraHosts are a create request's extra hosts as runwhp takes them:
// TestcontainersHost is the host, by host-gateway, whatever address it was
// given. On runwhp's default network the SSH container's address is every
// container's own; the host's ports are reached straight through the
// gateway instead, on any network, which is what exposeHostPorts promises.
func ExtraHosts(hosts []string) []string {
	var out []string
	for i, h := range hosts {
		name, _, ok := strings.Cut(h, ":")
		if !ok {
			name, _, _ = strings.Cut(h, "=")
		}
		if !strings.EqualFold(name, TestcontainersHost) {
			continue
		}
		if out == nil {
			out = append([]string(nil), hosts...)
		}
		out[i] = name + ":host-gateway"
	}
	if out == nil {
		return hosts
	}
	return out
}
