package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
)

// Seed the prior installation while stopped. Production Open must queue its
// own cleanup; a read must hide expired rows whether the sweep has run or not.
func TestInstalledApplicationRestartsReplyTraceRetention(t *testing.T) {
	options := applicationOptions(t)
	options.Entries = []string{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	open := func() *Application {
		a, err := Open(ctx, options)
		if a != nil {
			t.Cleanup(func() {
				if err := a.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	initial := open()
	if err := initial.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", options.Installation.Database)
	if err != nil {
		t.Fatal(err)
	}
	_, seedErr := db.ExecContext(ctx, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<2048)
        INSERT INTO reply_traces SELECT 's','old-'||x,1,'{"status":"expired"}' FROM n;
        INSERT INTO reply_traces VALUES('s','recent',?,'{"status":"retained"}')`, time.Now().UnixMilli())
	closeErr := db.Close()
	if seedErr != nil || closeErr != nil {
		t.Fatalf("seed reply traces: %v; %v", seedErr, closeErr)
	}

	a := open()
	request := func(id string, status int, value string) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/reply-trace?sceneId=s&messageId="+id, nil)
		sourceFixtureAuth(req, true)
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		var body struct{ Status string }
		if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Status != value {
			t.Fatalf("read %s: HTTP %d body=%s", id, rec.Code, rec.Body.String())
		}
	}
	request("old-2048", http.StatusNotFound, "")
	request("recent", http.StatusOK, "retained")
	trace := replytrace.Trace{SceneID: "s", Status: "written", Deliveries: []replytrace.Delivery{{MessageID: "new", SentAtMS: time.Now().UnixMilli()}}}
	if err := a.replyTraces.Record(ctx, trace); err != nil {
		t.Fatal(err)
	}
	request("new", http.StatusOK, "written")
	deadline := time.NewTicker(5 * time.Millisecond)
	defer deadline.Stop()
	for {
		var remaining int
		if err := a.Diagnostics.main.QueryRowContext(ctx, "SELECT count(*) FROM reply_traces WHERE sent_at_ms=1").Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining == 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("startup retention did not finish; %d remaining", remaining)
		case <-deadline.C:
		}
	}
	request("recent", http.StatusOK, "retained")
}
