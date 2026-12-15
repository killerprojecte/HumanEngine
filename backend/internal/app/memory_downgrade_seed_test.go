//go:build memory_downgrade_fixture && bundled_wasm && humanengine_icu && cgo

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
)

// TestSeedMemoryDowngrade only initializes a new disposable installation. The
// rollback writer must use the real OneBot endpoint, never a database mutation.
func TestSeedMemoryDowngrade(t *testing.T) {
	root := os.Getenv("HE_MEMORY_ROLLBACK_ROOT")
	if root == "" {
		t.Skip("isolated rollback drill only")
	}
	data := filepath.Join(root, "data")
	entries, err := os.ReadDir(data)
	if err != nil || len(entries) != 1 || entries[0].Name() != ".memory-roundtrip" {
		t.Fatal("expected fresh synthetic data directory")
	}
	auth := filepath.Join(root, "authority")
	entries, err = os.ReadDir(auth)
	if err != nil || len(entries) != 0 {
		t.Fatal("expected empty isolated authority directory")
	}
	ctx := t.Context()
	opts := applicationOptions(t)
	opts.Entries = []string{}
	opts.Installation.Database = filepath.Join(data, "humanengine.sqlite")
	opts.Installation.AuthorityDirectory = auth
	app, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err = app.Maintenance.CloseAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	db := app.models.Client.Budgets.(*providertransport.BudgetService).DB
	const scene = "ob:s:WyJzbm93bHVtYSIsIjQyIiwiZ3JvdXAiLCI5MDAiXQ"
	const sourceID = "ob:s:WyJzbm93bHVtYSIsIjQyIiwiZ3JvdXAiLCI5MDAiXQ:m:IjEwMSI"
	appRequest(t, app, http.MethodPut, "/api/scenes/"+scene, map[string]any{"id": scene, "adapterId": "snowluma", "accountId": "42", "platformSceneId": "900", "kind": "group", "name": "Fixture", "learningEnabled": true, "participationEnabled": false, "proactiveEnabled": false, "memoryReadEnabled": true, "personalizationEnabled": true})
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
	a := save(sourceID, "root-A", "linked", "", "")
	b := save("two", "surviving-B", "linked", a, "")
	if save("three", "surviving-B", "linked", "", "") != b {
		t.Fatal("alternate proof did not merge")
	}
	c := save("four", "bound-C", "linked", b, "Stale candidate edge")
	d := save("five", "independent-D", "valid", "", "Valid control edge")

	if v, e := state(b); v != 2 || e != 0 {
		t.Fatalf("wrong seed state: %d/%d", v, e)
	}
	payload, err := json.Marshal(map[string]string{"scene": scene, "source": sourceID, "a": a, "b": b, "c": c, "d": d})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(data, ".memory-oracle.json"), payload, 0644); err != nil {
		t.Fatal(err)
	}
}
