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

// A clean, versioned read should not wait for the only writer. Pending
// invalidation and a selected v0 record still require the real writer.
func TestEpisodeAdminColdWriter(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	ctx := t.Context()
	if err := app.Maintenance.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fresh", "foreign"} {
		appRequest(t, app, http.MethodPut, "/api/scenes/"+id, map[string]any{
			"id": id, "adapterId": "fixture", "accountId": "fixture", "platformSceneId": id,
			"kind": "group", "name": "Fixture", "learningEnabled": true, "participationEnabled": false,
			"proactiveEnabled": false, "memoryReadEnabled": true, "personalizationEnabled": true,
		})
	}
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
	t.Run("cold-clean", func(t *testing.T) {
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
				response.Items[0].Record.Content != want {
				t.Errorf("writer held: %d %s", out.Code, out.Body)
			}
		}()
		if after := workspace(t); after != before {
			t.Fatal("GET mutated workspace jobs or items")
		}
		t.Log("workspace unchanged: no items, pending jobs identical")
	})

	waitingForWriter := func(t *testing.T, request context.Context, person string) <-chan *httptest.ResponseRecorder {
		t.Helper()
		before := db.Stats().WaitCount
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- get(request, person) }()
		for db.Stats().WaitCount == before {
			select {
			case out := <-done:
				t.Fatalf("expected writer wait: %d %s", out.Code, out.Body)
			case <-request.Done():
				t.Fatal(request.Err())
			case <-time.After(time.Millisecond):
			}
		}
		return done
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
		done := waitingForWriter(t, request, "legacy-person")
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

	// B depends on A but has an independent second proof. When A loses
	// support, purging B's history changes its epoch, invalidating C's
	// reference. A per-record qualification alone would still return C.
	for _, scene := range []string{"foreign", "fresh"} {
		t.Run("pending-cascade-"+scene, func(t *testing.T) {
			save := func(message, content, parent string) string {
				t.Helper()
				source := memoryToolObject("sceneId", scene, "messageId", message, "senderId", "linked")
				evidence := source.Clone()
				_ = evidence.Set("available", true)
				_ = evidence.Set("isBot", false)
				in := memoryToolObject("sceneId", scene, "simulation", false, "provenance", "source-only",
					"sourceEvidence", []any{evidence})
				if parent != "" {
					var v, epoch int
					if err := db.QueryRow("SELECT version,deletion_epoch FROM memory_assertion_state WHERE assertion_id=?", parent).Scan(&v, &epoch); err != nil {
						t.Fatal(err)
					}
					_ = in.Set("provenance", "contextual")
					_ = in.Set("dependencyMemoryIds", []any{parent})
					_ = in.Set("dependencyParentReferences", []any{memoryToolObject("id", parent, "version", float64(v), "deletionEpoch", float64(epoch))})
				}
				input := memoryToolObject("kind", "experience", "content", content,
					"subject", memoryToolObject("kind", "self", "sourceMessageId", message), "sources", []any{source})
				result, err := app.Semantic.Memory.Propose(t.Context(), in, input, memoryservice.ProposalOptions{})
				if err != nil || result.Status != "saved" {
					t.Fatalf("proposal %s: %+v %v", message, result, err)
				}
				return field(result.Memory, "id").(string)
			}
			a := save("one", "root-A", "")
			b := save("two", "surviving-B", a)
			if save("three", "surviving-B", "") != b {
				t.Fatal("alternative proof did not merge")
			}
			save("four", "bound-C", b)
			person, expectedID, expectedBody := "authorized", field(record, "id").(string), want
			if scene == "fresh" {
				person, expectedID, expectedBody = "linked", b, "surviving-B"
				if out := get(t.Context(), person); out.Code != http.StatusOK || !strings.Contains(out.Body.String(), `"content":"bound-C"`) {
					t.Fatalf("missing pre-recall child: %d %s", out.Code, out.Body)
				}
			}
			// Simulate a legacy pending tombstone, not the current atomic Recall.
			if _, err := db.Exec("INSERT INTO recall_tombstones VALUES(?, 'one', '2026-10-28T12:00:00.000Z')", scene); err != nil {
				t.Fatal(err)
			}
			request, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			tx, err := db.BeginTx(request, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec("UPDATE memories SET content=content WHERE id=?", a); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			done := waitingForWriter(t, request, person)
			if err = tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			out := <-done
			var response struct {
				Enabled bool
				Items   []struct{ Record struct{ ID, Content string } }
			}
			if request.Err() != nil || out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &response) != nil ||
				!response.Enabled || len(response.Items) != 1 || response.Items[0].Record.ID != expectedID || response.Items[0].Record.Content != expectedBody {
				t.Fatalf("cleanup not respected: %v %d %s", request.Err(), out.Code, out.Body)
			}
			var version, epoch int
			if err := db.QueryRow("SELECT version,deletion_epoch FROM memory_assertion_state WHERE assertion_id=?", b).Scan(&version, &epoch); err != nil || version != 3 || epoch != 1 {
				t.Fatalf("expected B v3 epoch1 after purge, got v%d epoch%d %v", version, epoch, err)
			}
			t.Logf("waited for cleanup, writer released: %v, B v%d epoch%d, returned %s", time.Since(start), version, epoch, expectedBody)
			// The cascade itself can leave C pending after its parent epoch
			// changes. Don't let that cause the next case's writer wait.
			if err := app.Semantic.Memory.RefreshSupport(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}

}
