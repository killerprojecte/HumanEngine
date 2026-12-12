package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
)

// A new group message is enqueued for learning before the participation gate.
// Holding the application's sole writer afterwards must not prevent the first
// Planner request. Accounting and dispatch still wait for the real writer.
func TestInstalledPlannerStartsDuringBackgroundWriter(t *testing.T) {
	const followup = "Can you double-check the venue for tomorrow's rehearsal?"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	entered, ready := make(chan struct{}), make(chan struct{})
	close(ready)
	var learner, decisions, plans, sends atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-planner" {
			t.Error("missing fixture credential")
			http.Error(w, "unauthorized", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if bytes.Contains(body, []byte(`"model":"held-learning"`)) {
			learner.Add(1)
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":""}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err := serveMixedLoadModelTo(w, r, entered, ready, &decisions, &plans, &sends, followup); err != nil {
			t.Error(err)
			http.Error(w, "invalid foreground request", 400)
		}
	}))
	defer provider.Close()
	a, err := Open(ctx, applicationOptions(t))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		if err := a.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	defer cancel()
	req := func(method, path string, value any) any {
		t.Helper()
		if object, ok := value.(*jsjson.Object); ok {
			b, err := jsjson.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			value = json.RawMessage(b)
		}
		return appRequest(t, a, method, path, value)
	}
	settings := req("GET", "/api/settings", nil).(*jsjson.Object)
	for k, v := range map[string]any{"sourceEventRevisionsEnabled": true, "debounceMs": float64(0), "learningBatchMs": float64(100), "learningMaxWaitMs": float64(100), "learningMinIntervalMs": float64(0), "learningRetryAttempts": float64(1)} {
		if err := settings.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	req("PUT", "/api/settings", settings)
	models := fmt.Sprintf(`{"providers":[{"id":"loopback","name":"Fixture","protocol":"openai-chat","baseUrl":%q,"retryCount":0,"timeoutMs":10000}],"credentials":{"loopback":{"action":"set","value":"synthetic-planner"}},"models":[{"id":"m","providerId":"loopback","displayName":"Foreground","apiModelName":"mixed-load","capabilities":["text","tools"]},{"id":"l","providerId":"loopback","displayName":"Learning","apiModelName":"held-learning","capabilities":["text","tools"]}],"routes":[{"role":"planner","orderedModelIds":["m"],"timeoutMs":10000},{"role":"replyer","orderedModelIds":["m"],"timeoutMs":10000},{"role":"learning","orderedModelIds":["l"],"timeoutMs":10000}]}`, provider.URL+"/v1")
	req("PUT", "/api/models", json.RawMessage(models))
	const plugin = "/api/plugins/runtime-fixture/"
	req("PUT", plugin+"config", map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "followupText": followup})
	req("PUT", plugin+"enabled", map[string]bool{"enabled": true})
	initial := req("POST", plugin+"actions/inspect", map[string]any{})
	sceneID := field(field(initial, "scene"), "id").(string)
	var scene *jsjson.Object
	for _, row := range req("GET", "/api/scenes", nil).([]any) {
		if field(row, "id") == sceneID {
			scene = row.(*jsjson.Object)
		}
	}
	if scene == nil {
		t.Fatal("missing adapter scene")
	}
	_ = scene.Set("learningEnabled", true)
	_ = scene.Set("participationEnabled", true)
	req("PUT", "/api/scenes/"+url.PathEscape(sceneID), scene)
	resume := make(chan struct{})
	// Pause only at the boundary after the real learning extension. This
	// avoids timing the test against debounce or relying on a slow provider.
	detach := a.Engine.Runtime.AddExtension(&botruntime.Extension{Received: func(message *botruntime.Object, s botruntime.Scene) error {
		if s.ID != sceneID || field(message, "id") == field(initial, "source") {
			return nil
		}
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	defer detach()
	request := httptest.NewRequest(http.MethodPost, plugin+"actions/new-source", strings.NewReader("{}")).WithContext(ctx)
	sourceFixtureAuth(request, true)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	received := make(chan struct{})
	go func() { defer close(received); a.ServeHTTP(response, request) }()
	for learner.Load() < 1 || a.Learning.Coordinator.Status().Completed != 1 {
		select {
		case <-ctx.Done():
			t.Fatalf("learning not seen: %+v", a.Learning.Coordinator.Status())
		case <-time.After(5 * time.Millisecond):
		}
	}
	db := a.models.Client.Budgets.(*providertransport.BudgetService).DB
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer conn.Close()
		if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer conn.ExecContext(context.Background(), "ROLLBACK")
		start := time.Now()
		close(resume)
		select {
		case <-entered:
			t.Logf("Planner decision reached the provider with the writer held in %v", time.Since(start))
		case <-time.After(4 * time.Second):
			t.Fatalf("waiting for first Planner request while writer held: learning=%d decision=%d", learner.Load(), decisions.Load())
		}
	}()
	select {
	case <-received:
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		view, err := a.Engine.Runtime.Snapshot(sceneID)
		if err != nil {
			t.Fatal(err)
		}
		if view.Active == 0 && view.Pending == 0 && slices.ContainsFunc(view.Messages, func(m *jsjson.Object) bool { return field(m, "senderId") == "bot" }) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("foreground turn did not finish", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	delivered := req("POST", plugin+"actions/inspect", map[string]any{})
	if learner.Load() != 1 || decisions.Load() != 1 || plans.Load() != 1 || sends.Load() != 1 || len(field(delivered, "sent").([]any)) != 1 {
		t.Fatalf("expected one learning call, decision, plan and delivery: learning=%d decision=%d plan=%d sends=%d", learner.Load(), decisions.Load(), plans.Load(), sends.Load())
	}
}
