package memoryservice

import (
	"context"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestWorkspacePreflightDoesNotHoldAuthorityDuringRead(t *testing.T) {
	admin, f, other := peopleFenceFixture(t, 2, "")
	ctx := t.Context()
	p, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	exposureMust(t, err)
	defer p.CloseAndWait(context.Background())
	d := admin.memory.d
	d.ReadPublisher = p
	s, err := New(d)
	exposureMust(t, err)
	callbacks := 0
	err = s.readCurrentPlans(ctx, func(r *commitments.ReadService) error {
		callbacks++
		if peopleFenceHeld(t, other) {
			t.Fatal("pure workspace preflight held the physical sidecar reservation")
		}
		return r.AssertReady()
	})
	exposureMust(t, err)
	if callbacks != 1 {
		t.Fatalf("unchanged preflight ran %d times", callbacks)
	}
}
