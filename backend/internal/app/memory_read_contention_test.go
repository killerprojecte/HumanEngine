package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
)

func TestCurrentMemoryViewsAndModelReadsDoNotNeedWriterConnection(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	appRequest(t, app, http.MethodPut, "/api/scenes/read-scope", json.RawMessage(`{
		"id":"read-scope","adapterId":"fixture","accountId":"fixture","platformSceneId":"read-scope",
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
	const text = "telescope observation was clear"
	record := memoryPatchObject(t, json.RawMessage(`{
		"scope":{"kind":"scene","sceneId":"read-scope","personId":"fixture-person"},
		"content":"telescope observation was clear","kind":"experience",
		"importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`))
	if _, err = app.Semantic.Memory.Create(ctx, record); err != nil {
		t.Fatal(err)
	}
	type probe struct{ path, want string }
	requests := []probe{
		{"/api/memory-people?sceneId=read-scope", "fixture-person"},
		{"/api/memory-people/profile?sceneId=read-scope&personId=fixture-person", text},
		{"/api/memory-episodes?sceneId=read-scope", text},
		{"/api/memory-working-set?sceneId=read-scope", text},
	}
	check := func(q probe) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, q.path, nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer synthetic-token")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), q.want) {
			t.Fatalf("%s: %d %s", q.path, w.Code, w.Body.String())
		}
	}
	// Establish the actual workspace metadata before testing the read-only path.
	for _, q := range requests {
		check(q)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	for _, q := range requests {
		check(q)
	}
	ticket, err := app.Engine.Read.Require(ctx, "read-scope")
	if err != nil || !ticket.PersonalizationEnabled() {
		t.Fatalf("model read ticket: %v", err)
	}
	if err = app.Engine.Read.Assert(ctx, ticket); err != nil {
		t.Fatal(err)
	}
	scene := memoryservice.Context{SceneID: "read-scope"}
	records, err := app.Semantic.Memory.Search(ctx, scene, "telescope observation", "", nil)
	if err != nil || len(records) != 1 || field(records[0], "content") != text {
		t.Fatalf("model search returned %d rows, err=%v", len(records), err)
	}
	refs, err := app.Semantic.Memory.CaptureExposedReferences(ctx, scene, records)
	if err != nil || len(refs) != 1 || refs[0].Version <= 0 {
		t.Fatalf("existing model receipt: %+v, %v", refs, err)
	}
}
