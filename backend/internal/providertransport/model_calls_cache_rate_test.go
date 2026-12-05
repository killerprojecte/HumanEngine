package providertransport

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelcalls"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
)

type cacheRateUsageSink chan modelservice.AttemptObservation

func (s cacheRateUsageSink) Record(_ context.Context, e modelservice.AttemptObservation, _ map[string]float64) error {
	s <- e
	return nil
}

func TestModelCallCacheRateSurvivesUnknownBilledPartition(t *testing.T) {
	m := diagnosticModels(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":"unreported"}}}`)
	})
	calls := make(chan modelcalls.Observation, 1)
	m.Calls = callSinkFunc(func(_ context.Context, e modelcalls.Observation) error { calls <- e; return nil })
	usage := make(cacheRateUsageSink, 1)
	m.Usage = usage
	value, err := m.Complete(t.Context(), diagnosticRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer value.Release()
	if err = m.CloseAndWait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if value.Usage["known"] != false || value.Usage["cacheKnown"] == true {
		t.Fatalf("malformed provider usage is not billable: %v", value.Usage)
	}
	select {
	case c := <-calls:
		u := c.Usage
		if u == nil || u.Input == nil || *u.Input != 100 || u.CacheRead == nil || *u.CacheRead != 0 || u.CacheWrite != nil {
			t.Fatalf("invalid per-call reading or invented write: %+v", u)
		}
	default:
		t.Fatal("missing completed model call observation")
	}
	select {
	case c := <-usage:
		u := c.Usage
		if u == nil || u.Known || u.CacheKnown || u.CacheRateInputTokens == nil || *u.CacheRateInputTokens != 100 ||
			u.CacheRateReadTokens == nil || *u.CacheRateReadTokens != 0 {
			t.Fatalf("missing independently observed rate: %+v", u)
		}
	default:
		t.Fatal("missing aggregate usage outcome")
	}
}
