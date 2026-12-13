package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestMaintenanceEnabledSnapshotAndCommitBarrier(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	appRequest(t, app, http.MethodPut, "/api/scenes/maintenance", json.RawMessage(`{
      "id":"maintenance","adapterId":"fixture","accountId":"fixture","platformSceneId":"maintenance",
      "kind":"group","name":"Synthetic","learningEnabled":false,"participationEnabled":false,
      "proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	settings := appRequest(t, app, http.MethodGet, "/api/settings", nil).(*jsjson.Object)
	_ = settings.Set("memoryWorkingSetEnabled", true)
	raw, err := jsjson.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	appRequest(t, app, http.MethodPut, "/api/settings", json.RawMessage(raw))

	// Build genuine jobs and stage their exact metadata for one later transaction.
	app.Maintenance.Dispose()
	var jobs [2]struct{ kind, id, value string }
	for i, text := range []string{"first maintenance record", "second distinct record"} {
		_, err := app.Semantic.Memory.Create(ctx, memoryToolObject("scope", memoryToolObject("kind", "scene", "sceneId", "maintenance", "personId", "fixture-person"), "kind", "experience", "content", text))
		if err != nil {
			t.Fatal(err)
		}
		j := &jobs[i]
		if err = db.QueryRowContext(ctx, "DELETE FROM memory_working_set_jobs WHERE scene_id='maintenance' RETURNING kind,entity_id,value").Scan(&j.kind, &j.id, &j.value); err != nil {
			t.Fatal(err)
		}
	}

	func() {
		held, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		if _, err = held.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer held.ExecContext(context.Background(), "ROLLBACK")
		returned := make(chan struct{})
		go func() {
			app.Maintenance.Start()
			app.Maintenance.Configure()
			app.Maintenance.Cancel()
			close(returned)
		}()
		select {
		case <-returned:
		case <-time.After(2 * time.Second):
			t.Fatal("synchronous maintenance feature check waited for the writer")
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/memory-people?sceneId=maintenance", nil)
		sourceFixtureAuth(req, true)
		res := httptest.NewRecorder()
		app.ServeHTTP(res, req)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "fixture-person") {
			t.Fatalf("held writer: %d %s", res.Code, res.Body)
		}
	}()

	// Both notifications precede COMMIT; the second is coalesced into the
	// first timer. A WAL-only discovery here would see zero jobs and stop.
	err = app.Diagnostics.authority.WithWriteSession(ctx, db, func(s *recovery.WriteSession) error {
		waits := db.Stats().WaitCount
		for _, j := range jobs {
			if _, e := s.Exec("INSERT INTO memory_working_set_jobs(scene_id,kind,entity_id,value) VALUES('maintenance',?,?,?)", j.kind, j.id, j.value); e != nil {
				return e
			}
			app.Maintenance.NotifyInSession(s)
		}
		var visible int
		if e := app.readPublisher.Publish(ctx, func(c *sql.Conn) ([]byte, error) {
			return nil, c.QueryRowContext(ctx, "SELECT count(*) FROM memory_working_set_jobs WHERE scene_id='maintenance'").Scan(&visible)
		}, func([]byte) error { return nil }); e != nil {
			return e
		}
		if visible != 0 {
			return errors.New("uncommitted jobs visible")
		}
		until := time.Now().Add(2 * time.Second)
		for db.Stats().WaitCount == waits && time.Now().Before(until) {
			time.Sleep(time.Millisecond)
		}
		if db.Stats().WaitCount == waits {
			t.Error("queue discovery did not wait for the pending commit")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var pending, completed int
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		err = db.QueryRowContext(ctx, `SELECT
              (SELECT count(*) FROM memory_working_set_jobs WHERE scene_id='maintenance'),
              (SELECT count(*) FROM memory_working_set_items WHERE scene_id='maintenance')`).Scan(&pending, &completed)
		if err != nil {
			t.Fatal(err)
		}
		if pending == 0 && completed == len(jobs) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("background notifications lost: pending=%d completed=%d", pending, completed)
}
