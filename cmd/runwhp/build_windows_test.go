//go:build windows

package main

import "testing"

// TestBuildEntitlements reads --allow as buildx does: comma-separated,
// repeatable, network.host granted, security.insecure taken, others
// refused.
func TestBuildEntitlements(t *testing.T) {
	for _, c := range []struct {
		allow []string
		host  bool
		err   string
	}{
		{nil, false, ""},
		{[]string{"network.host"}, true, ""},
		{[]string{"security.insecure"}, false, ""},
		{[]string{"security.insecure, network.host"}, true, ""},
		{[]string{"security.insecure", "network.host"}, true, ""},
		{[]string{"network.host,device"}, false, "invalid value network.host,device: unknown entitlement device"},
	} {
		host, err := buildEntitlements(c.allow)
		if host != c.host || (err == nil) != (c.err == "") || (err != nil && err.Error() != c.err) {
			t.Errorf("%q: %v, %v; want %v, %q", c.allow, host, err, c.host, c.err)
		}
	}
}
