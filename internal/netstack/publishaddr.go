package netstack

import (
	"fmt"
	"net/netip"
	"os"
	"strings"
)

// PublishAddressEnv names the setting for the addresses a port published
// without one listens on.
const PublishAddressEnv = "RUNWHP_PUBLISH_ADDRESS"

// DefaultPublishAddresses are the addresses a port published without one
// listens on: RUNWHP_PUBLISH_ADDRESS, a comma-separated list, or 127.0.0.1
// and ::1, the host's loopback addresses, so that a client trying
// localhost as ::1 first, as Python's and .NET Framework's do, finds the
// port at once, where Windows takes 2 s to refuse it; ::1 is left out
// where the host has no IPv6. Docker listens on every address, 0.0.0.0
// and ::; runwhp keeps to the host's loopback unless told otherwise, as
// listening on other addresses has Windows Firewall ask whether to allow
// it.
func DefaultPublishAddresses() ([]netip.Addr, error) {
	v := strings.TrimSpace(os.Getenv(PublishAddressEnv))
	if v == "" {
		as := []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1})}
		if HasIPv6Loopback() {
			as = append(as, netip.IPv6Loopback())
		}
		return as, nil
	}
	return ParsePublishAddresses(v)
}

// ParsePublishAddresses reads a comma-separated list of addresses to
// publish ports on, IPv6 ones bracketed or not. An address named twice is
// taken once.
func ParsePublishAddresses(v string) ([]netip.Addr, error) {
	var as []netip.Addr
	for _, s := range strings.Split(v, ",") {
		s = strings.TrimSpace(s)
		a, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
		if err != nil || a.Zone() != "" {
			return nil, fmt.Errorf("%s=%q: %q is not an IP address", PublishAddressEnv, v, s)
		}
		a = a.Unmap()
		dup := false
		for _, b := range as {
			dup = dup || a == b
		}
		if !dup {
			as = append(as, a)
		}
	}
	return as, nil
}
