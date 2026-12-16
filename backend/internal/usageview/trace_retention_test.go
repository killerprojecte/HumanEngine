package usageview

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
)

func TestTraceRetentionYieldsAndResumesAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "retention.sqlite") + "?_journal_mode=WAL"
	for _, restart := range []bool{false, true} {
		db, err := sql.Open("sqlite3", path)
		must(err)
		db.SetMaxOpenConns(1)
		must(installation.InitializeStoreSchema(ctx, db))
		var worker *Retention
		traces, err := replytrace.OpenManaged(ctx, db, func() { worker.Request() })
		must(err)
		if !restart {
			_, err = db.ExecContext(ctx, `WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<385)
      INSERT INTO reply_traces SELECT 'old',printf('%d',i),1,'{}' FROM seq
      UNION ALL SELECT 'live','1',?,'{}'`, time.Now().UnixMilli())
			must(err)
		}
		pending := func(want int) {
			t.Helper()
			var n, live int
			must(db.QueryRowContext(ctx, "SELECT count(*),sum(scene_id='live') FROM reply_traces").Scan(&n, &live))
			if n != want+1 || live != 1 {
				t.Fatal("retention", n, live, want)
			}
		}
		if restart {
			pending(257)
		}
		signal := make(chan struct{})
		batch := func(c context.Context) (bool, error) {
			more, e := traces.PruneBatch(c)
			if e != nil {
				return false, e
			}
			if !restart {
				close(signal)
				<-c.Done()
				return false, c.Err()
			}
			if !more {
				close(signal)
			}
			return more, nil
		}
		worker = NewWriter(db).StartRetention(func(context.Context) (bool, error) { return false, nil }, func(e error) { t.Error(e) }, batch)
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if !restart {
			// The first batch committed and released the sole W, even while the
			// retention owner is still blocked.
			pending(257)
		}
		must(worker.CloseAndWait(ctx))
		if restart {
			pending(0)
		} else {
			pending(257)
		}
		must(db.Close())
	}
}
