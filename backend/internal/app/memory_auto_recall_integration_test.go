package app

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestInstalledAutomaticRecallTracksScopeAndPolicy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	a, err := Open(ctx, applicationOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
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
	_ = settings.Set("debounceMs", float64(0))
	_ = settings.Set("groupTurnCooldownMs", float64(0))
	req("PUT", "/api/settings", settings)
	req("PUT", "/api/models", json.RawMessage(`{"providers":[{"id":"p","name":"Synthetic","protocol":"runtime-fixture:deterministic","baseUrl":"https://synthetic.invalid","retryCount":0,"timeoutMs":10000}],"models":[{"id":"m","displayName":"Synthetic","providerId":"p","apiModelName":"synthetic","capabilities":["text","tools"]}],"routes":[{"role":"planner","orderedModelIds":["m"],"timeoutMs":10000},{"role":"replyer","orderedModelIds":["m"],"timeoutMs":10000}]}`))
	const plugin = "/api/plugins/runtime-fixture/"
	req("PUT", plugin+"config", map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "automaticRecallMode": true, "followupText": "Please send the rehearsal location to the visitors."})
	req("PUT", plugin+"enabled", map[string]bool{"enabled": true})
	inspect := func() any { return req("POST", plugin+"actions/inspect", map[string]any{}) }
	sceneID := field(field(inspect(), "scene"), "id").(string)
	var scene *jsjson.Object
	for _, row := range req("GET", "/api/scenes", nil).([]any) {
		if field(row, "id") == sceneID {
			scene = row.(*jsjson.Object)
		}
	}
	if scene == nil {
		t.Fatal("fixture scene was not registered")
	}
	create := func(scope, content string) {
		t.Helper()
		req("POST", "/api/memories", map[string]any{"scope": map[string]any{"kind": "scene", "sceneId": scope}, "kind": "fact", "content": content})
	}
	create(sceneID, "The rehearsal location is the fourth floor.")
	create(sceneID, "The rehearsal soundtrack was exported yesterday.")
	create("unrelated-scene", "The rehearsal location is on the second floor.")
	_ = scene.Set("participationEnabled", true)
	_ = scene.Set("learningEnabled", false)
	scenePath := "/api/scenes/" + url.PathEscape(sceneID)
	req("PUT", scenePath, scene)
	run := func(want int) any {
		t.Helper()
		req("POST", plugin+"actions/new-source", map[string]any{})
		for {
			out := inspect()
			if len(field(out, "sent").([]any)) == want {
				return out
			}
			select {
			case <-ctx.Done():
				t.Fatalf("fixture did not deliver: %v %+v", ctx.Err(), out)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	out := run(1)
	recalls := field(out, "automaticRecallReads").([]any)
	replyEvidence, _ := jsjson.Stringify(field(out, "automaticRecallReplies"))
	if len(recalls) != 1 || len(recalls[0].([]any)) != 1 || field(recalls[0].([]any)[0], "content") != "The rehearsal location is the fourth floor." ||
		!strings.Contains(replyEvidence, "fourth floor") || (strings.Contains(replyEvidence, "second floor") || strings.Contains(replyEvidence, "soundtrack")) || field(out, "modelCalls") != float64(3) {
		t.Fatalf("expected one authorized record and decision/plan/reply, got %+v", out)
	}
	_ = scene.Set("personalizationEnabled", false)
	req("PUT", scenePath, scene)
	out = run(2)
	recalls = field(out, "automaticRecallReads").([]any)
	if len(recalls) != 2 || len(recalls[1].([]any)) != 0 || field(out, "modelCalls") != float64(6) {
		t.Fatalf("disabled personalization leaked evidence or caused a retry: %+v", out)
	}
}
