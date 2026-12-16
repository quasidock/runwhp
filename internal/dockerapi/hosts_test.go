package dockerapi

import (
	"slices"
	"testing"
)

func TestExtraHosts(t *testing.T) {
	in := []string{"db:10.0.0.5", "host.testcontainers.internal:10.0.2.15", "Host.Testcontainers.Internal=172.18.0.3", "gw:host-gateway"}
	want := []string{"db:10.0.0.5", "host.testcontainers.internal:host-gateway", "Host.Testcontainers.Internal:host-gateway", "gw:host-gateway"}
	if got := ExtraHosts(in); !slices.Equal(got, want) {
		t.Errorf("ExtraHosts = %q", got)
	}
	if in[1] != "host.testcontainers.internal:10.0.2.15" {
		t.Error("ExtraHosts changed its argument")
	}
	plain := []string{"a:1.2.3.4"}
	if got := ExtraHosts(plain); &got[0] != &plain[0] {
		t.Error("copied hosts it left alone")
	}
	if got := ExtraHosts(nil); got != nil {
		t.Errorf("nil: %q", got)
	}
}
