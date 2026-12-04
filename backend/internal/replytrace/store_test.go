package replytrace

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestReplyTraceRestartsAndExpiresPerMessage(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "trace.sqlite")
	open := func() (*sql.DB, *Store) {
		db, err := sql.Open("sqlite3", file)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Open(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return db, s
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	db, store := open()
	store.now = func() time.Time { return now }
	if err := store.Record(ctx, Trace{
		SceneID: "scene-a", TurnID: "turn-1",
		Participation: &Participation{Action: "reply", ReasonCode: "direct_question"},
		Plan:          &Plan{Strategy: "Answer the question."},
		Deliveries: []Delivery{
			{MessageID: "id", SentAtMS: now.UnixMilli()},
			{MessageID: "id-2", SentAtMS: now.Add(time.Second).UnixMilli()},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, store = open()
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	check := func(scene, id string, exists bool) {
		t.Helper()
		b, err := store.ReadOn(ctx, conn, scene, id)
		if !exists {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("%s/%s should not be retained: %s, %v", scene, id, b, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		var got Trace
		if err := json.Unmarshal(b, &got); err != nil || got.Plan == nil || got.Plan.Strategy != "Answer the question." ||
			got.Participation == nil || got.Participation.ReasonCode != "direct_question" {
			t.Fatalf("missing decisions after restart: %s, %v", b, err)
		}
	}
	store.now = func() time.Time { return now }
	check("scene-a", "id", true)
	check("scene-b", "id", false)
	now = now.Add(24 * time.Hour)
	check("scene-a", "id", false)
	check("scene-a", "id-2", true)
}
