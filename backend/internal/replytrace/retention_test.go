package replytrace

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestManagedTraceExpiryIsBoundedAndAtomic(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "traces.sqlite")+"?_journal_mode=WAL")
	must(err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	wakes := 0
	s, err := OpenManaged(ctx, db, func() { wakes++ })
	must(err)
	now := time.UnixMilli(1800000000000)
	s.now = func() time.Time { return now }
	at := now.Add(-24 * time.Hour).UnixMilli()
	_, err = db.ExecContext(ctx, `WITH RECURSIVE seq(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM seq WHERE i<399)
 INSERT INTO reply_traces SELECT 'a',printf('%d',i),?1-i,'{}' FROM seq
 UNION ALL SELECT 'b','399',?1+1,'{}'
 UNION ALL SELECT 'a','held',?1+2,'{}'`, at)
	must(err)
	count := func(want int) {
		t.Helper()
		var n int
		must(db.QueryRowContext(ctx, "SELECT count(*) FROM reply_traces").Scan(&n))
		if n != want {
			t.Fatalf("rows=%d, want %d", n, want)
		}
	}
	input := Trace{SceneID: "a", Deliveries: []Delivery{{"fresh", at + 1}, {"expired", at}, {"held", at + 1}}}
	_, err = db.ExecContext(ctx, "CREATE TRIGGER fail_expiry BEFORE DELETE ON reply_traces BEGIN SELECT raise(ABORT,'expiry failure'); END")
	must(err)
	if err = s.Record(ctx, input); err == nil || wakes != 0 {
		t.Fatal("expiry failure committed or woke", err, wakes)
	}
	count(402)
	_, err = db.ExecContext(ctx, "DROP TRIGGER fail_expiry")
	must(err)
	must(s.Record(ctx, input))
	count(403 - 16)
	if wakes != 1 {
		t.Fatal("missing cleanup request")
	}
	var boundary, held int64
	must(db.QueryRowContext(ctx, `SELECT (SELECT sent_at_ms FROM reply_traces WHERE scene_id='a' AND message_id='0'),
 (SELECT sent_at_ms FROM reply_traces WHERE scene_id='a' AND message_id='held')`).Scan(&boundary, &held))
	if boundary != at || held != at+2 {
		t.Fatal("wrong candidate or older update", boundary, held)
	}
	check := func(scene, id string, visible bool) {
		t.Helper()
		c, err := db.Conn(ctx)
		must(err)
		defer c.Close()
		_, err = s.ReadOn(ctx, c, scene, id)
		if visible && err != nil || !visible && !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("visibility %s/%s: %v", scene, id, err)
		}
	}
	check("a", "0", false) // still physically present at exactly the cutoff
	check("a", "expired", false)
	check("a", "fresh", true)
	check("a", "399", false)
	check("b", "399", true)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.PruneBatch(stopped); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	count(403 - 16)
	for _, remaining := range []int{256, 128, 0} {
		more, err := s.PruneBatch(ctx)
		must(err)
		if !more {
			t.Fatal("full batch prematurely stopped")
		}
		count(remaining + 3)
	}
	if more, err := s.PruneBatch(ctx); err != nil || more {
		t.Fatal(more, err)
	}
	check("b", "399", true)
	now = now.Add(time.Millisecond)
	check("a", "fresh", false)
	check("b", "399", false)
	check("a", "held", true)
}
