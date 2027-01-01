package externaladapter

import (
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRedBagClaimReservationAndReconnect(t *testing.T) {
	b := newRedBagSession()
	const id = "synthetic-scoped-redbag"
	if b.reserve(0, id, "fresh") {
		t.Fatal("unverified capability allowed a claim")
	}
	b.supported = true
	if b.reserve(0, id, "fresh") {
		t.Fatal("unobserved message allowed a claim")
	}
	b.candidates[id] = "fresh"
	if b.reserve(0, id, "stale") {
		t.Fatal("replayed old source accepted")
	}
	var claims atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b.reserve(0, id, "fresh") {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("duplicate claim attempts: %d", claims.Load())
	}
	b.reset()
	if b.reserve(0, id, "fresh") || b.reserve(1, id, "fresh") {
		t.Fatal("stale connection allowed claim")
	}
	b.supported = true
	b.candidates[id] = "fresh"
	if b.reserve(1, id, "fresh") {
		t.Fatal("ambiguous prior attempt retried on reconnect")
	}
	b.candidates["new-redbag"] = "fresh"
	if !b.reserve(1, "new-redbag", "fresh") {
		t.Fatal("new red bag could not be claimed")
	}
}

// The native scope, not a guest's claimable flag, owns recipient validation.
// A message_id targets the first wallet element even if another follows.
func TestExclusiveRedBagRecipientProjection(t *testing.T) {
	scope := scope{adapter: "snowluma", account: "42", onebot: true, redBags: true}
	for _, tc := range []struct {
		name, input string
		eligible    bool
	}{
		{"ordinary", `[{"type":"redbag","description":"wish"}]`, true},
		{"self", `[{"type":"redbag","description":"wish","platformRecipientIds":["42"]}]`, true},
		{"other", `[{"type":"redbag","description":"wish","platformRecipientIds":["77"],"claimable":true}]`, false},
		{"missing", `[{"type":"redbag","description":"wish","platformRecipientIds":[]}]`, false},
		{"malformed", `[{"type":"redbag","description":"wish","platformRecipientIds":["42",null]}]`, false},
		{"first-wallet-other", `[{"type":"redbag","description":"wish","platformRecipientIds":["77"]},{"type":"redbag","description":"ordinary"}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := jsjson.Parse(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			parts, err := scope.projectParts(raw)
			if err != nil {
				t.Fatal(err)
			}
			row := redBagObject(jsjson.Member{Key: "parts", Value: parts})
			if got := hasClaimableRedBag(row); got != tc.eligible {
				t.Fatalf("claimability = %t, want %t", got, tc.eligible)
			}
			p := parts[0].(*jsjson.Object)
			if _, leaked := p.Get("platformRecipientIds"); leaked {
				t.Fatal("raw platform IDs escaped the adapter")
			}
			if tc.name == "self" {
				x, _ := p.Get("recipientIds")
				ids := x.([]any)
				if len(ids) != 1 || ids[0] != "bot" {
					t.Fatalf("self: %v", ids)
				}
			}
		})
	}
}
