package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
)

func TestAdminLegacyCascadeFirstRead(t *testing.T) {
	cases := []struct{ name, path string }{
		{"directory", "/api/memory-people?sceneId=legacy-scene"},
		{"profile", "/api/memory-people/profile?sceneId=legacy-scene&personId=linked&page=1&limit=20"},
		{"relations", "/api/memory-relations?sceneId=legacy-scene"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			opts := applicationOptions(t)
			opts.Entries = []string{}
			var current *Application
			t.Cleanup(func() {
				if current != nil {
					if e := current.Shutdown(context.Background()); e != nil {
						t.Error(e)
					}
				}
			})
			open := func() (*Application, *sql.DB) {
				app, err := Open(ctx, opts)
				if err != nil {
					t.Fatal(err)
				}
				current = app
				if err := app.Maintenance.CloseAndWait(ctx); err != nil {
					t.Fatal(err)
				}
				return app, app.models.Client.Budgets.(*providertransport.BudgetService).DB
			}
			app, db := open()
			const scene = "legacy-scene"
			appRequest(t, app, http.MethodPut, "/api/scenes/"+scene, map[string]any{"id": scene, "adapterId": "fixture", "accountId": "fixture", "platformSceneId": scene, "kind": "group", "name": "Fixture", "learningEnabled": true, "participationEnabled": false, "proactiveEnabled": false, "memoryReadEnabled": true, "personalizationEnabled": true})
			settings := appRequest(t, app, http.MethodGet, "/api/settings", nil).(*jsjson.Object)
			_ = settings.Set("memoryGraphEnabled", true)
			raw, err := jsjson.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			appRequest(t, app, http.MethodPut, "/api/settings", json.RawMessage(raw))
			state := func(id string) (v, epoch int) {
				if err := db.QueryRow("SELECT version,deletion_epoch FROM memory_assertion_state WHERE assertion_id=?", id).Scan(&v, &epoch); err != nil {
					t.Fatal(err)
				}
				return
			}
			save := func(msg, body, person, parent, relation string) string {
				source := memoryToolObject("sceneId", scene, "messageId", msg, "senderId", person)
				evidence := source.Clone()
				_ = evidence.Set("available", true)
				_ = evidence.Set("isBot", false)
				in := memoryToolObject("sceneId", scene, "simulation", false, "provenance", "source-only", "sourceEvidence", []any{evidence})
				if parent != "" {
					v, e := state(parent)
					_ = in.Set("provenance", "contextual")
					_ = in.Set("dependencyMemoryIds", []any{parent})
					_ = in.Set("dependencyParentReferences", []any{memoryToolObject("id", parent, "version", float64(v), "deletionEpoch", float64(e))})
				}
				proposal := memoryToolObject("kind", "claim", "content", body, "epistemicKind", "explicit", "subject", memoryToolObject("kind", "self", "sourceMessageId", msg), "sources", []any{source})
				opt := memoryservice.ProposalOptions{}
				if relation != "" {
					_ = proposal.Set("relations", []any{memoryToolObject("predicate", "participates_in", "personId", person,
						"target", memoryToolObject("kind", "new", "entityKind", "plan", "title", relation), "polarity", "positive", "modality", "asserted", "temporalScope", "current", "conditions", []any{})})
					ids := []string{msg + "-entity", msg + "-relation"}
					opt = memoryservice.ProposalOptions{GraphEnabled: true, GraphAutoAdmission: true, RelationID: func() string { id := ids[0]; ids = ids[1:]; return id }}
				}
				out, e := app.Semantic.Memory.Propose(ctx, in, proposal, opt)
				if e != nil || out.Status != "saved" {
					t.Fatalf("proposal %s: %+v %v", msg, out, e)
				}
				if relation != "" && (out.Relations == nil || len(out.Relations.Created) != 1) {
					t.Fatalf("no relation for %s: %+v", msg, out.Relations)
				}
				return field(out.Memory, "id").(string)
			}
			a := save("one", "root-A", "linked", "", "")
			b := save("two", "surviving-B", "linked", a, "")
			if save("three", "surviving-B", "linked", "", "") != b {
				t.Fatal("alternate proof did not merge")
			}
			c := save("four", "bound-C", "linked", b, "Stale candidate edge")
			save("five", "independent-D", "valid", "", "Valid control edge")
			if _, err = db.Exec("INSERT INTO recall_tombstones VALUES(?, 'one', '2026-10-28T12:00:00.000Z')", scene); err != nil {
				t.Fatal(err)
			}
			if e := app.Shutdown(context.Background()); e != nil {
				t.Fatal(e)
			}
			current = nil
			app, db = open()
			if v, e := state(b); v != 2 || e != 0 {
				t.Fatalf("fixture pre-cleaned on reopen: B v%d epoch%d", v, e)
			}
			if v, e := state(c); v != 1 || e != 0 {
				t.Fatalf("fixture pre-cleaned on reopen: C v%d epoch%d", v, e)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, tc.path, nil)
			sourceFixtureAuth(req, true)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, req)
			v, e := state(b)
			body := w.Body.String()
			t.Logf("first %s: status=%d B=%d/%d", tc.name, w.Code, v, e)
			var shaped struct {
				Total  int
				People []struct {
					PersonID    string
					RecordCount int
				}
				Records []struct{ ID, Content string }
				Items   []json.RawMessage
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &shaped) != nil {
				t.Fatalf("wrong response: %d %s", w.Code, body)
			}
			switch tc.name {
			case "directory":
				count := -1
				for _, p := range shaped.People {
					if p.PersonID == "linked" {
						count = p.RecordCount
					}
				}
				if count != 1 {
					t.Errorf("directory linked count=%d, want 1: %s", count, body)
				}
			case "profile":
				if len(shaped.Records) != 1 || shaped.Records[0].ID != b || strings.Contains(body, "bound-C") {
					t.Errorf("wrong profile records: %s", body)
				}
				if strings.Contains(body, `"total":`) && shaped.Total != 1 {
					t.Errorf("wrong profile total: %s", body)
				}
			case "relations":
				if !strings.Contains(body, "Valid control edge") || strings.Contains(body, "Stale candidate edge") {
					t.Errorf("wrong edges: %s", body)
				}
			}
			if v != 3 || e != 1 {
				t.Errorf("support cleanup not applied: B v%d epoch%d; want v3 epoch1", v, e)
			}
		})
	}
}
