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

// Unlike the warm/manual-only fixture, this installation has unsupported
// learned rows and has never built workspace metadata. They must not move a
// scoped GET onto the write connection or leak unqualified evidence.
func TestScopedAdminMemoryReadsDoNotWaitForMaintenance(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	appRequest(t, app, http.MethodPut, "/api/scenes/fresh-scope", json.RawMessage(`{
		"id":"fresh-scope","adapterId":"fixture","accountId":"fixture","platformSceneId":"fresh-scope",
		"kind":"group","name":"Fixture","learningEnabled":false,"participationEnabled":false,
		"proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	settings := appRequest(t, app, http.MethodGet, "/api/settings", nil).(*jsjson.Object)
	for _, feature := range []string{"memoryEpisodesEnabled", "memoryWorkingSetEnabled", "memoryGraphEnabled", "memorySemanticEnabled", "memoryExperienceEnabled"} {
		_ = settings.Set(feature, true)
	}
	raw, err := jsjson.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	appRequest(t, app, http.MethodPut, "/api/settings", json.RawMessage(raw))
	const text = "synthetic authorized astronomy record"
	record := memoryPatchObject(t, json.RawMessage(`{
		"scope":{"kind":"scene","sceneId":"fresh-scope","personId":"fixture-person"},
		"content":"synthetic authorized astronomy record","kind":"experience",
		"importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`))
	if _, err = app.Semantic.Memory.Create(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	for _, scene := range []string{"unrelated-scope", "fresh-scope"} {
		id := "stale-" + scene
		if _, err := db.Exec(`INSERT INTO memories (id,scope_key,person_id,content,fingerprint,value)
			VALUES (?,?,'fixture-person','unsupported fixture',?,json_object('id',?,'scope',json_object('kind','scene','sceneId',?,'personId','fixture-person'),'origin','learned','lineageStatus','verified','status','active','kind','experience','content','unsupported fixture','sources',json_array(),'learnedAt','2026-01-02T00:00:00.000Z'))`,
			id, "scene:"+scene, id, id, scene); err != nil {
			t.Fatal(err)
		}
	}
	// Trigger real Experience lifecycle work while the other five views use
	// the same installation; their read paths must not join the writer queue.
	if _, err := db.Exec(`INSERT INTO memory_experience_policies VALUES('due-experience','fresh-scope',1,'{
		"id":"due-experience","version":1,"sceneId":"fresh-scope",
		"action":"exact_person_before_semantic","condition":{"kind":"person_question","personId":"fixture-person"},
		"status":"active","supportIds":[],"counterexampleIds":[],"generationRoots":[],"generationFamilies":[],
		"createdAt":"2020-01-01T00:00:00.000Z","expiresAt":"2020-01-07T00:00:00.000Z"}')`); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held := true
	defer func() {
		if held {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
		}
	}()
	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct{ path, want string }{
		{"/api/memory-experience?sceneId=fresh-scope&status=suspended", `"id":"due-experience"`},
		{"/api/memory-people?sceneId=fresh-scope", "fixture-person"},
		{"/api/memory-people/profile?sceneId=fresh-scope&personId=fixture-person", text},
		{"/api/memory-episodes?sceneId=fresh-scope", text},
		{"/api/memory-working-set?sceneId=fresh-scope", text},
		{"/api/memory-relations?sceneId=fresh-scope", `"enabled":true`},
		{"/api/memory-semantics?sceneId=fresh-scope", `"enabled":true`},
	} {
		t.Run(p.path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 900*time.Millisecond)
			defer cancel()
			req := httptest.NewRequest(http.MethodGet, p.path, nil).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer synthetic-token")
			w := httptest.NewRecorder()
			start := time.Now()
			app.ServeHTTP(w, req)
			body := w.Body.String()
			t.Logf("latency=%s", time.Since(start))
			if err := ctx.Err(); err != nil || w.Code != 200 || !strings.Contains(body, p.want) || strings.Contains(body, "unsupported fixture") {
				t.Fatalf("http=%d err=%v body=%s", w.Code, err, body)
			}
			if strings.HasPrefix(p.path, "/api/memory-working-set?") && !strings.Contains(body, `"metadataRevision":0`) {
				t.Fatalf("cold read must not claim to have rebuilt metadata: %s", body)
			}
		})
	}
	if _, err := conn.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	held = false
	req := httptest.NewRequest(http.MethodPost, "/api/memory-working-set/rebuild", strings.NewReader(`{"sceneId":"fresh-scope"}`)).WithContext(t.Context())
	req.Header.Set("Authorization", "Bearer synthetic-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"metadataRevision":1`) {
		t.Fatalf("explicit workspace rebuild did not persist current metadata: %d %s", w.Code, w.Body)
	}
}
