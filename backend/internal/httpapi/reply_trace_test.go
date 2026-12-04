package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
)

func TestReplyTraceHTTPBySceneAndPlatformID(t *testing.T) {
	s, db, authority, _, _ := configurationFixture(t)
	s.token = "synthetic-token"
	store, err := replytrace.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := recovery.NewReadPublisher(t.Context(), db, authority)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.CloseAndWait(context.Background())
	if err = s.WithProjectionPublisher(pub); err != nil {
		t.Fatal(err)
	}
	if err = s.WithReplyTraces(store); err != nil {
		t.Fatal(err)
	}
	if err = store.Record(t.Context(), replytrace.Trace{
		SceneID: "scene", TurnID: "synthetic-turn",
		Participation: &replytrace.Participation{Action: "reply", ReasonCode: "direct_question"},
		Plan:          &replytrace.Plan{Strategy: "Answer the question."},
		Deliveries:    []replytrace.Delivery{{MessageID: "platform-id", SentAtMS: time.Now().UnixMilli()}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		query, method, token string
		status               int
	}{
		{"sceneId=scene&messageId=platform-id", "GET", "", 401},
		{"sceneId=scene&messageId=platform-id", "GET", "synthetic-token", 200},
		{"sceneId=scene&messageId=platform-id", "HEAD", "synthetic-token", 200},
		{"sceneId=other&messageId=platform-id", "GET", "synthetic-token", 404},
		{"sceneId=scene&messageId=unknown", "GET", "synthetic-token", 404},
		{"sceneId=scene&messageId=&messageId=platform-id", "GET", "synthetic-token", 400},
	} {
		req := httptest.NewRequest(c.method, replyTracePath+"?"+c.query, nil)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != c.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s", c.query, w.Code, w.Body.String())
		}
		if c.method == "HEAD" && w.Body.Len() != 0 {
			t.Fatal("HEAD returned a body")
		}
		if c.method == "GET" && c.status == 200 {
			var got replytrace.Trace
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil ||
				got.TurnID != "synthetic-turn" || got.Participation == nil ||
				got.Participation.ReasonCode != "direct_question" ||
				got.Plan == nil || got.Plan.Strategy != "Answer the question." {
				t.Fatalf("%v: %s", err, w.Body.String())
			}
		}
	}
}
