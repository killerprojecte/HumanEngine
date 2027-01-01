package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/messagerelations"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelcalls"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/observabilitystore"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
	"github.com/killerprojecte/HumanEngine/backend/internal/socialstate"
)

func TestV2ObservabilityTurnInspectorAndEntityResolverHTTP(t *testing.T) {
	ctx := context.Background()
	_, db, authority, _, _ := configurationFixture(t)
	if err := installation.InitializeStoreSchema(ctx, db); err != nil {
		t.Fatal(err)
	}

	_, err := db.ExecContext(ctx, `
		INSERT INTO scenes(id, value) VALUES('scene-alpha', '{"id":"scene-alpha","name":"研发讨论群","kind":"group","adapterId":"snowluma","platformSceneId":"9001"}');
		INSERT INTO scene_member_profiles(scene_id, person_id, platform_user_id, display_name, avatar_url, raw_json, updated_at)
		VALUES('scene-alpha', 'ob:u:alice', '10086', 'Alice', '', '{}', '2026-12-30T00:00:00.000Z');
	`)
	if err != nil {
		t.Fatal(err)
	}

	events, err := observabilitystore.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	relations, err := messagerelations.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	traces, err := replytrace.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	calls := modelcalls.New(db)
	social, err := socialstate.NewStore(db, authority, nil)
	if err != nil {
		t.Fatal(err)
	}

	nowMS := time.Now().UnixMilli()
	if err = relations.RecordInbound(ctx, messagerelations.Row{SceneID: "scene-alpha", MessageID: "msg-in-1", SenderID: "ob:u:alice", SentAtMS: nowMS - 1000}); err != nil {
		t.Fatal(err)
	}
	if err = relations.BindTurnAndDeliveries(ctx, "scene-alpha", "turn-77", []string{"msg-in-1"}, []messagerelations.DeliveryBinding{{MessageID: "msg-out-1", SentAtMS: nowMS}}); err != nil {
		t.Fatal(err)
	}
	if err = traces.Record(ctx, replytrace.Trace{
		SceneID:    "scene-alpha",
		TurnID:     "turn-77",
		Status:     "replied",
		Reason:     "direct_reply",
		TargetIDs:  []string{"msg-in-1"},
		Steps:      []replytrace.Step{{Stage: "replyer", Status: "completed", ModelID: "gpt-test", DurationMS: 420}},
		Deliveries: []replytrace.Delivery{{MessageID: "msg-out-1", SentAtMS: nowMS}},
	}); err != nil {
		t.Fatal(err)
	}
	inTok, outTok := 120.0, 45.0
	if err = calls.Record(ctx, modelcalls.Observation{
		At: time.Now().UTC().Format(time.RFC3339Nano), ModelID: "gpt-test", ProviderID: "openai", APIModel: "gpt-4o",
		Role: "replyer", Event: "model.completed", Attempt: 1, DurationMS: 420, TransportMode: "stream",
		Usage: &modelcalls.Usage{Known: true, Input: &inTok, Output: &outTok},
		SceneID: "scene-alpha", TurnID: "turn-77", Stage: "replyer",
	}); err != nil {
		t.Fatal(err)
	}
	events.Enqueue(observability.Event{Level: "info", Module: "runtime", Code: "runtime.turn.completed", SceneID: "scene-alpha", TurnID: "turn-77", Stage: "turn", Message: "Turn completed"})
	_ = events.CloseAndWait(ctx)

	srv, err := New(db, authority, "secret-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.WithReplyTraces(traces); err != nil {
		t.Fatal(err)
	}
	publisher, err := recovery.NewReadPublisher(ctx, db, authority)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = publisher.CloseAndWait(context.Background()) })
	if err = srv.WithModelCalls(calls, publisher); err != nil {
		t.Fatal(err)
	}
	if err = srv.WithSocialState(social); err != nil {
		t.Fatal(err)
	}
	if err = srv.WithV2ObservabilityAndRelations(events, relations); err != nil {
		t.Fatal(err)
	}

	// 1. POST /api/entities/resolve
	body, _ := json.Marshal(map[string]any{
		"sceneIds": []string{"scene-alpha"},
		"people":   []map[string]string{{"sceneId": "scene-alpha", "personId": "ob:u:alice"}},
		"messages": []map[string]string{{"sceneId": "scene-alpha", "messageId": "msg-out-1"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/entities/resolve", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("entities/resolve failed: %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("研发讨论群")) || !bytes.Contains(rec.Body.Bytes(), []byte("Alice")) {
		t.Fatalf("entities/resolve missing resolved names: %s", rec.Body.String())
	}

	// 2. GET /api/turn-inspector?turnId=turn-77
	req2 := httptest.NewRequest(http.MethodGet, "/api/turn-inspector?turnId=turn-77", nil)
	req2.Header.Set("Authorization", "Bearer secret-token")
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("turn-inspector failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var waterfall turnInspectorResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &waterfall); err != nil {
		t.Fatal(err)
	}
	if waterfall.Trace == nil || len(waterfall.Messages) != 2 || len(waterfall.ModelCalls) != 1 || len(waterfall.Events) != 1 {
		t.Fatalf("unexpected waterfall payload: %+v", waterfall)
	}
}
