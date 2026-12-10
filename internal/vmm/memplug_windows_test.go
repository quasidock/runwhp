package vmm

import (
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// A report run has not taken yet gives way to a newer one, but an OOM kill
// it reported does not: init reports a kill only once, and as the guest
// reports every 20 ms after it, a busy host would lose it.
func TestMemPlugDeliverKeepsOOM(t *testing.T) {
	m := &memPlug{reports: make(chan *guestspec.MemoryReport, 1)}
	m.deliver(&guestspec.MemoryReport{High: 1})
	m.deliver(&guestspec.MemoryReport{High: 2})
	if r := <-m.reports; r.High != 2 || r.OOM != "" {
		t.Errorf("got %+v, want the newer report", r)
	}

	m.deliver(&guestspec.MemoryReport{High: 3, OOM: "the guest ran out"})
	newer := &guestspec.MemoryReport{High: 4, MemTotal: 100}
	m.deliver(newer)
	m.deliver(&guestspec.MemoryReport{High: 5, MemTotal: 200})
	r := <-m.reports
	if r.High != 5 || r.MemTotal != 200 || r.OOM != "the guest ran out" {
		t.Errorf("got %+v, want the newest report with the kill", r)
	}
	if newer.OOM != "" {
		t.Error("deliver changed a report it was given")
	}
	select {
	case r := <-m.reports:
		t.Errorf("another report: %+v", r)
	default:
	}
}
