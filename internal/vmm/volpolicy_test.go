package vmm

import (
	"testing"

	"github.com/quasidock/runwhp/internal/container"
)

func TestDecideHeld(t *testing.T) {
	for _, tc := range []struct {
		h              holder
		want, creating heldAction
	}{
		{holder{}, heldWait, heldWait},
		{holder{Found: true, Status: container.Creating}, heldWait, heldWait},
		{holder{Found: true, Status: container.Created}, heldReprepare, heldReprepare},
		{holder{Found: true, Status: container.Running}, heldServe, heldRefuse},
		// Between boots: its next takes the disk again, unless another
		// has it first.
		{holder{Found: true, Status: container.Restarting}, heldWait, heldRefuse},
		{holder{Found: true, Status: container.Created, Exclusive: true}, heldRefuse, heldRefuse},
		{holder{Found: true, Status: container.Running, Exclusive: true}, heldRefuse, heldRefuse},
	} {
		if got := decideHeld(tc.h, false); got != tc.want {
			t.Errorf("decideHeld(%+v) = %v, want %v", tc.h, got, tc.want)
		}
		if got := decideHeld(tc.h, true); got != tc.creating {
			t.Errorf("decideHeld(%+v), creating, = %v, want %v", tc.h, got, tc.creating)
		}
	}
}
