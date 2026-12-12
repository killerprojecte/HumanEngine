package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"
)

// A real SQLite writer must not delay an ordinary status read. A changed
// committed snapshot must invalidate both coverage and retained counts.
func TestEmbeddingIndexWALRead(t *testing.T) {
	a, db := memoryDeleteApplication(t, "synthetic-token")
	count := 20
	if n, _ := strconv.Atoi(os.Getenv("HE_INDEX_TEST_ROWS")); n > 0 {
		count = n
	}
	if _, err := db.ExecContext(t.Context(), `WITH RECURSIVE ids(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n<?)
    INSERT INTO memories SELECT 'm-'||n,'scene:s',NULL,'fixture','fixture-'||n,json_object('id','m-'||n,'scope',json_object('kind','scene','sceneId','s'),'origin','manual','content','fixture','kind','fact','status','active','confidence',0.8,'importance','medium','sources',json_array(),'learnedAt','2026-01-01T00:00:00.000Z') FROM ids`, count); err != nil {
		t.Fatal(err)
	}
	read := func(ctx context.Context, eligible, retained int) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/embedding-index", nil)
		sourceFixtureAuth(req, true)
		rec := httptest.NewRecorder()
		start := time.Now()
		a.ServeHTTP(rec, req)
		t.Logf("%d rows HTTP %d in %s", count, rec.Code, time.Since(start))
		var got struct {
			Coverage struct{ Eligible, Indexed, Pending int }
			Retained struct{ Vectors int }
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Coverage.Eligible != eligible || got.Coverage.Indexed != 0 || got.Coverage.Pending != eligible || got.Retained.Vectors != retained {
			t.Fatalf("HTTP %d %s", rec.Code, rec.Body.String())
		}
	}
	read(t.Context(), count, 0)
	read(t.Context(), count, 0)
	if _, err := db.ExecContext(t.Context(), `UPDATE memories SET value=json_set(value,'$.internalUse',1) WHERE id='m-1'; INSERT INTO vector_spaces VALUES('retained','{"generation":"g"}'); INSERT INTO memory_vectors VALUES('m-1','retained',x'00000000');`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(t.Context(), "DELETE FROM memories"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	read(ctx, count-1, 1)
	read(ctx, count-1, 1)
}
