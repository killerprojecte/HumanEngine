package projections

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// The old projection owner has real FTS5 rows, but no locator. Tests use
// the admitted, quarantined staging connection, never a live read session.
func stagedLexicalRows(t *testing.T) (*fixture, *recovery.Maintenance, *sql.Conn) {
	t.Helper()
	ctx := t.Context()
	f := setup(t)
	f.state(t, "a", 2, 0, false)
	_, err := f.db.ExecContext(ctx, `
        UPDATE recovery_gate SET value=json_set(value,'$.state','quarantine');
        CREATE VIRTUAL TABLE memory_fts USING fts5(
            assertion_id UNINDEXED, scope_key UNINDEXED, person_id UNINDEXED, content
        );
        INSERT INTO memory_fts(rowid,assertion_id,scope_key,person_id,content) VALUES
            (11,'a','scene:s','p','retired one'),
            (12,'a','scene:s','p','retired two'),
            (13,'b','scene:other','q','neighbor');
    `)
	must(t, err)
	owner, conn := admitStaged(t, f)
	return f, owner, conn
}

func admitStaged(t *testing.T, f *fixture) (*recovery.Maintenance, *sql.Conn) {
	t.Helper()
	ctx := t.Context()
	conn, err := f.db.Conn(ctx)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	owner, err := recovery.AdmitMaintenance(ctx, conn, f.path, f.authority)
	must(t, err)
	must(t, owner.PrepareReconciliationConnection(ctx))
	return owner, conn
}

func stagedProjection(t *testing.T, owner *recovery.Maintenance, tx *recovery.MaintenanceTx) *Coordinator {
	t.Helper()
	value, err := jsjson.Parse(`{"id":"a","status":"active","scope":{"kind":"scene","sceneId":"s","personId":"p"},"content":"replacement"}`)
	must(t, err)
	c, err := NewMaintenanceCoordinator(owner, tx, t.Context(), func() bool { return true }, func(_ *recovery.MaintenanceTx, id string) (*Object, error) {
		if id != "a" {
			return nil, fmt.Errorf("unexpected id %s", id)
		}
		return value.(*Object), nil
	}, Options{Now: func() float64 { return 2000 }, Token: randomToken})
	must(t, err)
	return c
}

func TestOfflineProjectionReplacesLegacyLexicalRows(t *testing.T) {
	ctx := t.Context()
	_, owner, conn := stagedLexicalRows(t)
	must(t, owner.InitializeOfflineMemory(ctx))
	must(t, owner.Apply(ctx, 1, func(tx *recovery.MaintenanceTx) error {
		c := stagedProjection(t, owner, tx)
		if err := c.Committed("a", 2, 0); err != nil {
			return err
		}
		result, err := c.Flush(ctx)
		if err != nil {
			return err
		}
		if result.Completed != 2 || result.Claimed != 2 {
			return fmt.Errorf("flush: %+v", result)
		}
		return nil
	}))
	var stale, replacement, neighbor, rows, links int
	must(t, conn.QueryRowContext(ctx, `SELECT
        (SELECT count(*) FROM memory_fts WHERE memory_fts MATCH 'retired'),
        (SELECT count(*) FROM memory_fts WHERE memory_fts MATCH 'replacement' AND assertion_id='a' AND scope_key='scene:s'),
        (SELECT count(*) FROM memory_fts WHERE memory_fts MATCH 'neighbor' AND assertion_id='b' AND scope_key='scene:other'),
        (SELECT count(*) FROM memory_fts),
        (SELECT count(*) FROM memory_fts_row_locator)`).Scan(&stale, &replacement, &neighbor, &rows, &links))
	if stale != 0 || replacement != 1 || neighbor != 1 || rows != 2 || links != 2 {
		t.Fatalf("completed jobs left retired=%d replacement=%d neighbor=%d rows=%d links=%d", stale, replacement, neighbor, rows, links)
	}
}

func TestOfflineProjectionRebuildAfterLegacyWriter(t *testing.T) {
	ctx := t.Context()
	f, owner, conn := stagedLexicalRows(t)
	must(t, owner.InitializeOfflineMemory(ctx))
	// Close the physical connection. A downgraded writer only knows the
	// virtual table. One prior rowid is reused by an unrelated assertion.
	must(t, conn.Close())
	must(t, f.db.Close())
	old, err := sql.Open("sqlite3", f.path)
	must(t, err)
	_, err = old.ExecContext(ctx, `
        DELETE FROM memory_fts WHERE assertion_id='a';
        INSERT INTO memory_fts(rowid,assertion_id,scope_key,person_id,content) VALUES
            (11,'c','scene:else',NULL,'other'),
            (12,'a','scene:s',NULL,'retired'),
            (14,'a','scene:s',NULL,'retired');
    `)
	must(t, err)
	must(t, old.Close())
	f.db, err = sql.Open("sqlite3", f.path)
	must(t, err)
	f.db.SetMaxOpenConns(1)
	owner, conn = admitStaged(t, f)
	readGate := func() string {
		var raw string
		must(t, conn.QueryRowContext(ctx, "SELECT value FROM recovery_gate WHERE id=1 AND json_extract(value,'$.state')='quarantine'").Scan(&raw))
		return raw
	}
	gate := readGate()
	for _, test := range []struct{ action, want string }{
		{"ABORT,'locator fault'", "locator fault"},
		{"IGNORE", "projection_locator_incomplete"},
	} {
		_, err = conn.ExecContext(ctx, `CREATE TRIGGER locator_fault BEFORE INSERT ON memory_fts_row_locator
            WHEN new.fts_rowid=14 BEGIN SELECT RAISE(`+test.action+`); END;`)
		must(t, err)
		if err = owner.InitializeOfflineMemory(ctx); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("locator rebuild did not surface %s: %v", test.action, err)
		}
		var prior int
		must(t, conn.QueryRowContext(ctx, "SELECT count(*) FROM memory_fts_row_locator WHERE assertion_id='a' AND fts_rowid IN (11,12)").Scan(&prior))
		after := readGate()
		if prior != 2 || after != gate {
			t.Fatalf("partial migration: prior pairs=%d, gate changed=%v", prior, after != gate)
		}
		_, err = conn.ExecContext(ctx, "DROP TRIGGER locator_fault")
		must(t, err)
	}
	for range 2 {
		must(t, owner.InitializeOfflineMemory(ctx))
	}
	cancel := errors.New("rollback")
	for _, rollback := range []bool{true, false} {
		err = owner.Apply(ctx, 1, func(tx *recovery.MaintenanceTx) error {
			if e := stagedProjection(t, owner, tx).Remove("a"); e != nil {
				return e
			}
			if rollback {
				return cancel
			}
			return nil
		})
		if rollback && !errors.Is(err, cancel) || !rollback && err != nil {
			t.Fatal(err)
		}
		var left, keep, pairs int
		must(t, conn.QueryRowContext(ctx, `SELECT
            (SELECT count(*) FROM memory_fts WHERE memory_fts MATCH 'retired'),
            (SELECT count(*) FROM memory_fts WHERE (assertion_id='b' AND rowid=13) OR (assertion_id='c' AND rowid=11)),
            (SELECT count(*) FROM memory_fts_row_locator JOIN memory_fts ON memory_fts.rowid=fts_rowid AND memory_fts.assertion_id=memory_fts_row_locator.assertion_id)`).Scan(&left, &keep, &pairs))
		want := 0
		if rollback {
			want = 2
		}
		if left != want || keep != 2 || pairs != 2+want {
			t.Fatalf("rollback=%v retired=%d keep=%d pairs=%d", rollback, left, keep, pairs)
		}
	}
}
