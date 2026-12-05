package usageview

import (
	"database/sql"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
)

func TestCacheRateUsesOnlyReportedReadsAndKeepsPricingIndependent(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := installation.InitializeStoreSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	writer := NewWriter(db)
	writer.now = func() time.Time { return now }
	n := func(x float64) *float64 { return &x }
	for _, usage := range []*modelservice.AttemptUsage{
		{Known: true, InputTokens: n(1000), OutputTokens: n(5)},                            // no read: exclude numerator and denominator
		{Known: true, InputTokens: n(100), OutputTokens: n(0), CacheReadInputTokens: n(0)}, // explicit miss: include its denominator
		{InputTokens: n(300), CacheRateInputTokens: n(300), CacheRateReadTokens: n(150)},   // read evidence survives invalid accounting
	} {
		e := modelservice.AttemptObservation{At: now, Role: "planner", ModelID: "m", ProviderID: "p", APIModelName: "remote", Completed: true, Usage: usage}
		if err = writer.Record(ctx, e, map[string]float64{"cacheReadUsdPerMillion": 1}); err != nil {
			t.Fatal(err)
		}
	}
	var calls, known, reportedRead, input, read, billingKnown, priced, writeKnown int
	if err := db.QueryRowContext(ctx, `SELECT calls,cache_rate_known_calls,cache_read_known_calls,cache_rate_input_tokens,cache_rate_read_tokens,cache_known_calls,priced_calls,cache_write_known_calls FROM model_usage`).Scan(&calls, &known, &reportedRead, &input, &read, &billingKnown, &priced, &writeKnown); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || known != 2 || reportedRead != 2 || input != 400 || read != 150 || billingKnown != 0 || priced != 0 || writeKnown != 0 {
		t.Fatalf("calls=%d known=%d reported_read=%d input=%d read=%d billing_known=%d priced=%d write_known=%d", calls, known, reportedRead, input, read, billingKnown, priced, writeKnown)
	}
}
