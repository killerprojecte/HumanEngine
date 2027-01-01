package observabilitystore

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	_ "github.com/mattn/go-sqlite3"
)

func TestObservabilityStoreAsyncFlushAndAfterSeqCursor(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "obs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	st, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	st.Enqueue(observability.Event{Level: "info", Module: "runtime", Code: "turn.started", SceneID: "scene-1", TurnID: "turn-1", Message: "Started"})
	st.Enqueue(observability.Event{Level: "error", Module: "model", Code: "model.failed", SceneID: "scene-1", TurnID: "turn-1", Diagnostic: &observability.Diagnostic{Summary: "Upstream timeout", Status: "failed", Failure: &observability.Failure{Code: "provider_timeout", HTTPStatus: 504}}})
	if err := st.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var zero int64 = 0
	p1, err := QueryOn(ctx, conn, Filter{AfterSeq: &zero, TurnID: "turn-1", Limit: 10})
	if err != nil || len(p1.Items) != 2 || p1.LatestSeq != 2 {
		t.Fatalf("unexpected initial query result: %+v err=%v", p1, err)
	}
	firstSeq := p1.Items[0].Seq
	p2, err := QueryOn(ctx, conn, Filter{AfterSeq: &firstSeq, Limit: 10})
	if err != nil || len(p2.Items) != 1 || p2.Items[0].Code != "model.failed" {
		t.Fatalf("unexpected incremental afterSeq result: %+v err=%v", p2, err)
	}
}
