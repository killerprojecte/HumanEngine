package externaladapter

import (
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
