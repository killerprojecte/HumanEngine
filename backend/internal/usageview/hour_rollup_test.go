package usageview

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsdate"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/nodeicu"
	"github.com/killerprojecte/HumanEngine/backend/internal/usagehours"
	"github.com/mattn/go-sqlite3"
)

func usageDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if err = installation.InitializeStoreSchema(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestUsageHourMigrationRollbackAndBoundaries(t *testing.T) {
	ctx := t.Context()
	db := usageDB(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	parser, err := jsdate.New("UTC")
	must(err)
	store := Store{Main: db, Dates: parser}
	c, err := db.Conn(ctx)
	must(err)
	must(c.Raw(func(raw any) error { return installation.UsageReadInitializer(parser)(raw.(*sqlite3.SQLiteConn)) }))
	must(c.Close())
	// Start from an old Node store containing repeated timestamps and
	// measurements with nonzero accounting fields.
	exec := func(query string) { t.Helper(); _, err := db.ExecContext(ctx, query); must(err) }
	exec(`DROP TRIGGER model_usage_hour_insert; DROP TRIGGER model_usage_hour_delete;
 DROP TRIGGER model_usage_hour_update; DROP TABLE model_usage_hours; DROP TABLE model_usage_hour_cursor;`)
	stamps := []string{"2026-10-03T15:00:00.000Z", "2026-10-03T15:29:59.999Z", "2026-10-03T15:30:00.000Z",
		"2026-10-03T15:59:59.999Z", "2026-11-01T04:59:59.999Z", "2026-11-01T05:00:00.000Z",
		"2026-11-01T05:45:12.500Z", "2026-11-01T05:45:12.500Z", "2026-11-01T05:45:12.500Z",
		"2026-11-01T06:10:00.100Z", "2026-11-01T06:59:59.999Z", "2026-11-01T18:14:59.999Z",
		"2026-11-01T18:15:00.000Z", "2026-11-01T23:59:59.999Z", "2026-11-02T00:00:00.000Z"}
	w := NewWriter(db)
	amount := float64(125)
	for i, stamp := range stamps {
		at, err := time.Parse(time.RFC3339Nano, stamp)
		must(err)
		w.now = func() time.Time { return at }
		must(w.Record(ctx, modelservice.AttemptObservation{Role: []string{"planner", "thinker"}[i%2], ModelID: fmt.Sprint("m-", i%3), ProviderID: "p", APIModelName: "api", Usage: &modelservice.AttemptUsage{Known: true, InputTokens: &amount, OutputTokens: &amount}}, map[string]float64{"inputUsdPerMillion": 125, "outputUsdPerMillion": 125}))
	}
	// Each raw result includes every accounting column and the exact bucket label.
	var queries []Range
	for _, zone := range []string{"", "UTC", "+05:45", "America/New_York", "Australia/Lord_Howe", "Asia/Shanghai"} {
		if zone != "" {
			var label string
			err = db.QueryRowContext(ctx, "SELECT usage_bucket(?,?,'hour')", stamps[0], zone).Scan(&label)
			if err != nil && strings.Contains(err.Error(), nodeicu.ErrUnavailable.Error()) {
				continue
			}
			must(err)
		}
		for _, bucket := range []string{"day", "hour"} {
			queries = append(queries,
				Range{"2026-10-03T15:00:00.000Z", "2026-11-02T00:00:00.000Z", bucket, zone},
				Range{"2026-10-03T15:29:59.999Z", "2026-11-01T18:15:00.000Z", bucket, zone},
				Range{"2026-11-01T05:45:12.500Z", "2026-11-01T05:50:00.000Z", bucket, zone})
		}
	}
	read := func() []string {
		t.Helper()
		c, err := db.Conn(ctx)
		must(err)
		defer c.Close()
		out := []string{}
		for i := range queries {
			page, e := store.QueryOn(ctx, c, &queries[i])
			must(e)
			raw, e := jsjson.Stringify(page.Rows)
			must(e)
			out = append(out, raw)
		}
		return out
	}
	expected := read()
	check := func() {
		t.Helper()
		for i, row := range read() {
			if row != expected[i] {
				t.Fatalf("bucket mismatch: %+v", queries[i])
			}
		}
	}
	must(installation.InitializeStoreSchema(ctx, db))
	check()
	for i := 0; i < 30; i++ {
		more, err := usagehours.Backfill(ctx, db, strings.TrimPrefix(rawUsageAfterDay, "model_id,provider_id,api_model,role,"), 2)
		must(err)
		check()
		if i == 3 {
			must(installation.InitializeStoreSchema(ctx, db))
			check()
		}
		if !more {
			break
		}
	}
	var stamp string
	must(db.QueryRowContext(ctx, "SELECT stamp FROM model_usage_hour_cursor").Scan(&stamp))
	if stamp != "" {
		t.Fatal("backfill did not finish")
	}
	// Direct SQL writes, including a rollback/reopen from an older binary,
	// must change the derived total in the very same transaction.
	exec("BEGIN; UPDATE model_usage_events SET calls=calls+3; DELETE FROM model_usage_events; ROLLBACK;")
	check()
	exec("UPDATE model_usage_events SET calls=2 WHERE rowid=1; DELETE FROM model_usage_events WHERE rowid=3;")
	updated := read()
	if reflect.DeepEqual(updated, expected) {
		t.Fatal("event edits not visible")
	}
	exec("DROP TABLE model_usage_hour_cursor")
	if !reflect.DeepEqual(updated, read()) {
		t.Fatal("projection disagrees with retained events")
	}
}

func TestUsageRetentionResumableAtomicBatches(t *testing.T) {
	ctx := t.Context()
	db := usageDB(t)
	w := NewWriter(db)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return at }
	event := modelservice.AttemptObservation{Role: "planner", ProviderID: "p", ModelID: "m"}
	if err := w.Record(ctx, event, nil); err != nil {
		t.Fatal(err)
	}
	const count = 2*maintenanceBatch + 1
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
 INSERT INTO model_usage_events SELECT e.* FROM model_usage_events e CROSS JOIN n;
 UPDATE model_usage SET calls=?`, count-1, count); err != nil {
		t.Fatal(err)
	}
	at = at.AddDate(0, 0, 120)
	check := func(want int) {
		t.Helper()
		var archived, retained, slots, total int
		if err := db.QueryRowContext(ctx, `SELECT coalesce((SELECT sum(calls) FROM model_usage_history),0),
     coalesce((SELECT sum(calls) FROM model_usage_events),0),
     coalesce((SELECT sum(calls) FROM model_usage_hours),0),(SELECT sum(calls) FROM model_usage)`).Scan(&archived, &retained, &slots, &total); err != nil {
			t.Fatal(err)
		}
		if archived != want || archived+retained != count || slots != retained || total != count {
			t.Fatalf("want %d archive; have archive=%d, retained=%d, rollup=%d, total=%d", want, archived, retained, slots, total)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_delete BEFORE DELETE ON model_usage_events BEGIN SELECT raise(ABORT,'test delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.compact(ctx); err == nil {
		t.Fatal("missed failure")
	}
	check(0)
	if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_delete"); err != nil {
		t.Fatal(err)
	}
	if more, err := w.compact(ctx); err != nil || !more {
		t.Fatalf("more=%v err=%v", more, err)
	}
	check(maintenanceBatch)
	completed := make(chan struct{}, 1)
	block := make(chan struct{})
	worker := w.StartRetention(func(context.Context) (bool, error) { completed <- struct{}{}; <-block; return false, nil }, func(err error) { t.Error(err) })
	select {
	case <-completed:
	case <-time.After(5 * time.Second):
		t.Fatal("archive blocked")
	}
	check(count)
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if err := worker.CloseAndWait(stop); !errors.Is(err, context.Canceled) {
		t.Fatal("unjoined retention permitted shutdown")
	}
	close(block)
	if err := worker.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}
}
