package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
)

func TestMemoryEpisodesActualSource(t *testing.T) {
	type proposal struct{ Context, Candidate json.RawMessage }
	var fixture struct {
		Node                       string
		Scenes, Seeds, Packed      []json.RawMessage
		SourceProposal, Commitment proposal
		Cases                      []struct {
			Name, Query, Method string
			Auth                bool
			Status              int
			Body                map[string]any
			Headers             map[string]string
			Workspace           struct{ Legacy int }
		}
	}
	raw, err := os.ReadFile("testdata/memory-episodes-source.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Cases) != 19 || fixture.Node != "v24.22.1" {
		t.Fatalf("invalid source oracle: %d %v", len(fixture.Cases), err)
	}
	app, db := memoryDeleteApplication(t, "synthetic-token")
	ctx := t.Context()
	// This oracle attributes workspace-table writes to the GET only. Stop
	// the independent maintenance consumer, as in the working-set oracle.
	if err := app.Maintenance.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, scene := range fixture.Scenes {
		o := memoryPatchObject(t, scene)
		id := field(o, "id").(string)
		if field(o, "kind") == "simulation" {
			exec("INSERT INTO scenes(id,value) VALUES(?,?)", id, string(scene))
		} else {
			appRequest(t, app, http.MethodPut, "/api/scenes/"+id, scene)
		}
	}
	add := func(rows []json.RawMessage) {
		for _, row := range rows {
			var o struct {
				ID, Content string
				Scope       struct {
					Kind, SceneID string
					PersonID      *string
				}
			}
			if err := json.Unmarshal(row, &o); err != nil {
				t.Fatal(err)
			}
			scope := "shared:public"
			if o.Scope.Kind == "scene" {
				scope = "scene:" + o.Scope.SceneID
			}
			exec("INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value) VALUES(?,?,?,?,?,?)", o.ID, scope, o.Scope.PersonID, o.Content, o.ID, string(row))
		}
	}
	add(fixture.Seeds)
	flag := func(changes map[string]any) {
		settings := appRequest(t, app, http.MethodGet, "/api/settings", nil)
		wire, err := jsjson.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal(wire, &object); err != nil {
			t.Fatal(err)
		}
		for k, v := range changes {
			object[k] = v
		}
		appRequest(t, app, http.MethodPut, "/api/settings", object)
	}
	memory := app.Semantic.Memory
	var learned string
	save := func(p proposal) memoryservice.ProposalResult {
		out, err := memory.Propose(ctx, memoryPatchObject(t, p.Context), memoryPatchObject(t, p.Candidate), memoryservice.ProposalOptions{})
		if err != nil || out.Status != "saved" {
			t.Fatalf("proposal: %+v %v", out, err)
		}
		return out
	}
	workspaceCounts := func(t *testing.T) (out [2]int) {
		t.Helper()
		for i, table := range []string{"memory_working_set_items", "memory_working_set_jobs"} {
			var present bool
			if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name=?)", table).Scan(&present); err != nil {
				t.Fatal(err)
			}
			if present {
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&out[i]); err != nil {
					t.Fatal(err)
				}
			}
		}
		return
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			switch c.Name {
			case "enabled-person":
				flag(map[string]any{"memoryEpisodesEnabled": true, "memoryCommitmentsEnabled": true, "memoryCommitmentsAnswerEnabled": false})
				out := save(fixture.SourceProposal)
				learned = field(out.Memory, "id").(string)
				save(fixture.Commitment)
			case "commitments-answer-on":
				flag(map[string]any{"memoryCommitmentsAnswerEnabled": true})
			case "after-recall":
				if _, err := memory.Recall(ctx, "scene", "episode-source"); err != nil {
					t.Fatal(err)
				}
			case "bounded-prefix":
				add(fixture.Packed)
			}
			before := workspaceCounts(t)
			req := httptest.NewRequest(c.Method, "/api/memory-episodes"+c.Query, nil).WithContext(ctx)
			const given = "12345678-1234-4123-8123-123456789012"
			req.Header.Set("X-Request-ID", given)
			sourceFixtureAuth(req, c.Auth)
			out := httptest.NewRecorder()
			app.ServeHTTP(out, req)
			if out.Code != c.Status {
				t.Fatalf("HTTP %d: %s; want %d", out.Code, out.Body, c.Status)
			}
			for key, want := range c.Headers {
				if got := out.Header().Get(key); got != want {
					t.Errorf("%s=%q want %q", key, got, want)
				}
			}
			requestID := out.Header().Get("X-Request-ID")
			if len(requestID) != 36 || requestID == given {
				t.Fatalf("invalid request ID %q", requestID)
			}
			var body map[string]any
			if out.Body.Len() != 0 {
				if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body["requestId"] != nil {
					if body["requestId"] != requestID {
						t.Fatal("request ID mismatch")
					}
					body["requestId"] = "<request-id>"
				}
				items, _ := body["items"].([]any)
				for _, raw := range items {
					item := raw.(map[string]any)
					if r, ok := item["record"].(map[string]any); ok && r["id"] == learned {
						r["id"], r["learnedAt"] = "@learned", "<learned>"
						item["time"].(map[string]any)["recordedAt"] = "<learned>"
					}
					if plan, ok := item["view"].(map[string]any); ok && plan["recordedAt"] != nil {
						plan["recordedAt"] = "<recorded>"
					}
				}
			}
			if !reflect.DeepEqual(body, c.Body) {
				got, _ := json.Marshal(body)
				want, _ := json.Marshal(c.Body)
				t.Fatalf("body %s; want %s", got, want)
			}
			var legacy int
			if err := db.QueryRowContext(ctx, "SELECT version FROM memory_assertion_state WHERE assertion_id='a-A'").Scan(&legacy); err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			if legacy != c.Workspace.Legacy {
				t.Errorf("legacy state %d want %d", legacy, c.Workspace.Legacy)
			}
			if after := workspaceCounts(t); after != before {
				t.Errorf("episodes changed workspace counts: %v → %v", before, after)
			}
		})
	}
	t.Run("does-not-run-workspace-refresh", func(t *testing.T) {
		add([]json.RawMessage{json.RawMessage(`{"id":"fixture-late","scope":{"kind":"scene","sceneId":"scene","personId":"fixture-late"},"status":"active","kind":"experience","content":"STALE_BODY","learnedAt":"2025-01-01T00:00:00.000Z","sources":[]}`)})
		// The former synchronous maintenance side effect must not execute.
		exec(`CREATE TRIGGER fixture_episode_late_source AFTER INSERT ON memory_working_set_items
			WHEN new.entity_id='fixture-late' BEGIN UPDATE memories SET value=json_set(value,'$.content','CHANGED_BODY') WHERE id='fixture-late'; END`)
		r := httptest.NewRequest(http.MethodGet, "/api/memory-episodes?sceneId=scene&personId=fixture-late", nil).WithContext(ctx)
		sourceFixtureAuth(r, true)
		out := httptest.NewRecorder()
		app.ServeHTTP(out, r)
		if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), "STALE_BODY") || strings.Contains(out.Body.String(), "CHANGED_BODY") {
			t.Fatalf("episode read ran workspace maintenance or hid the qualified row: %d %s", out.Code, out.Body)
		}
		var body string
		if err := db.QueryRowContext(ctx, "SELECT json_extract(value,'$.content') FROM memories WHERE id='fixture-late'").Scan(&body); err != nil || body != "STALE_BODY" {
			t.Fatalf("workspace maintenance triggered during read: %q %v", body, err)
		}
	})

}

// The ordinary admin read must neither wait for the only writer nor consume
// unrelated maintenance work. Legacy import is deliberately still a write.
func TestEpisodeAdminColdWriter(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	ctx := t.Context()
	if err := app.Maintenance.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	appRequest(t, app, http.MethodPut, "/api/scenes/fresh", json.RawMessage(`{
        "id":"fresh","adapterId":"fixture","accountId":"fixture","platformSceneId":"fresh",
        "kind":"group","name":"Fixture","learningEnabled":false,"participationEnabled":false,
        "proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	settings := appRequest(t, app, http.MethodGet, "/api/settings", nil).(*jsjson.Object)
	_ = settings.Set("memoryEpisodesEnabled", true)
	_ = settings.Set("memoryWorkingSetEnabled", true)
	raw, err := jsjson.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	appRequest(t, app, http.MethodPut, "/api/settings", json.RawMessage(raw))

	get := func(ctx context.Context, person string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/memory-episodes?sceneId=fresh&personId="+person, nil)
		sourceFixtureAuth(req, true)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}

	const want = "synthetic astronomy observation"
	record, err := app.Semantic.Memory.Create(ctx, memoryToolObject(
		"scope", memoryToolObject("kind", "scene", "sceneId", "fresh", "personId", "authorized"),
		"kind", "experience", "content", want))
	if err != nil {
		t.Fatal(err)
	}
	workspace := func(t *testing.T) (out [2]string) {
		t.Helper()
		for i, table := range []string{"memory_working_set_items", "memory_working_set_jobs"} {
			if err := db.QueryRow("SELECT json_group_array(json_array(scene_id,kind,entity_id,value)) FROM (SELECT * FROM " + table + " ORDER BY scene_id,kind,entity_id)").Scan(&out[i]); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	for _, scene := range []string{"", "foreign", "fresh"} {
		name := "cold-clean"
		if scene != "" {
			name = "cold-unsupported-" + scene
		}
		t.Run(name, func(t *testing.T) {
			if scene != "" {
				id := "unsupported-" + scene
				if _, err := db.Exec(`INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
                    VALUES (?,?,'authorized','unqualified',?,json_object('id',?,'scope',json_object('kind','scene','sceneId',?,'personId','authorized'),'origin','learned','lineageStatus','verified','status','active','kind','experience','content','unqualified','sources',json_array(),'learnedAt','2026-01-02T00:00:00.000Z'))`, id, "scene:"+scene, id, id, scene); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := db.Exec("DELETE FROM memories WHERE id=?", id); err != nil {
						t.Error(err)
					}
				}()
			}
			before := workspace(t)
			if before[0] != "[]" || before[1] == "[]" {
				t.Fatal("expected genuine pending metadata")
			}
			func() {
				conn, err := db.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				defer conn.ExecContext(context.Background(), "ROLLBACK")
				request, cancel := context.WithTimeout(t.Context(), 900*time.Millisecond)
				defer cancel()
				start := time.Now()
				out := get(request, "authorized")
				t.Logf("elapsed=%s context=%v bodyBytes=%d", time.Since(start), request.Err(), out.Body.Len())
				var response struct {
					Enabled bool
					Items   []struct{ Record struct{ ID, Content string } }
				}
				if request.Err() != nil || out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &response) != nil ||
					!response.Enabled || len(response.Items) != 1 || response.Items[0].Record.ID != field(record, "id") ||
					response.Items[0].Record.Content != want || strings.Contains(out.Body.String(), "unqualified") {
					t.Errorf("writer held: %d %s", out.Code, out.Body)
				}
			}()
			if after := workspace(t); after != before {
				t.Fatal("GET mutated workspace jobs or items")
			}
			t.Log("workspace unchanged: no items, pending jobs identical")
		})
	}

	// Make the old version visible to the read snapshot, then change the body
	// under the pending legacy import. The old detached value cannot authorize
	// this write, or be returned in place of the new source.
	t.Run("legacy-rechecks-in-writer", func(t *testing.T) {
		if _, err := db.Exec(`INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
            VALUES('legacy','scene:fresh','legacy-person','before','legacy',
            '{"id":"legacy","scope":{"kind":"scene","sceneId":"fresh","personId":"legacy-person"},"content":"before","kind":"experience","learnedAt":"2025-01-01T00:00:00.000Z","status":"active","sources":[]}')`); err != nil {
			t.Fatal(err)
		}
		request, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		tx, err := db.BeginTx(request, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err = tx.Exec(`UPDATE memories SET content='after', value=json_set(value,'$.content','after') WHERE id='legacy'`); err != nil {
			t.Fatal(err)
		}
		before := db.Stats().WaitCount
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- get(request, "legacy-person") }()
		for db.Stats().WaitCount == before {
			select {
			case out := <-done:
				t.Fatalf("legacy import did not wait for writer: %d %s", out.Code, out.Body)
			case <-request.Done():
				t.Fatal(request.Err())
			case <-time.After(time.Millisecond):
			}
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		got := <-done
		if request.Err() != nil || got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"items":[]`) {
			t.Fatalf("stale legacy value admitted: %v %d %s", request.Err(), got.Code, got.Body)
		}
		var n int
		if err = db.QueryRow("SELECT count(*) FROM memory_assertion_state WHERE assertion_id='legacy'").Scan(&n); err != nil || n != 0 {
			t.Fatalf("stale import: %d %v", n, err)
		}
		got = get(request, "legacy-person")
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"content":"after"`) {
			t.Fatalf("fresh read: %d %s", got.Code, got.Body)
		}
		if err = db.QueryRow("SELECT version FROM memory_assertion_state WHERE assertion_id='legacy'").Scan(&n); err != nil || n != 1 {
			t.Fatalf("fresh import: %d %v", n, err)
		}
		t.Log("committed mid-read edit: old value neither exposed nor imported; fresh read imported edited body at version 1")
	})
}
