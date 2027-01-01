package socialstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	_ "github.com/mattn/go-sqlite3"
)

func openTestSocialStore(t *testing.T) (*Store, func()) {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	authorityPath := filepath.Join(dir, "authority")
	if err := os.Mkdir(authorityPath, 0700); err != nil {
		t.Fatal(err)
	}
	ledger, err := sql.Open("sqlite3", filepath.Join(authorityPath, "authority.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ledger.Exec(`CREATE TABLE identity(id TEXT PRIMARY KEY,format INTEGER NOT NULL);INSERT INTO identity VALUES('12345678-1234-4123-8123-123456789012',1);CREATE TABLE revocations(sequence INTEGER PRIMARY KEY,previous_hash TEXT NOT NULL,payload TEXT NOT NULL,hash TEXT NOT NULL)`)
	_ = ledger.Close()
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(dir, "data")
	if err = os.Mkdir(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(dataDir, "humanengine.sqlite")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA journal_mode=WAL;CREATE TABLE recovery_gate(id INTEGER PRIMARY KEY,value TEXT NOT NULL);CREATE TABLE config(key TEXT PRIMARY KEY,value TEXT NOT NULL)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	gate, _ := json.Marshal(recovery.Gate{Head: recovery.Head{InstanceID: "12345678-1234-4123-8123-123456789012", Hash: strings.Repeat("0", 64)}, Authority: authorityPath, MinimumReader: 1, State: "ready"})
	if _, err = db.Exec("INSERT INTO recovery_gate VALUES(1,?)", string(gate)); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := installation.InitializeStoreSchema(ctx, db); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	authority, err := recovery.OpenWriter(ctx, authorityPath)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	st, err := NewStore(db, authority, nil)
	if err != nil {
		_ = authority.Close()
		_ = db.Close()
		t.Fatal(err)
	}
	return st, func() {
		_ = authority.Close()
		_ = db.Close()
	}
}

func TestSocialStateRelationalTablesConcurrencyNaNAndRecallScrub(t *testing.T) {
	st, cleanup := openTestSocialStore(t)
	defer cleanup()
	ctx := context.Background()

	snap, err := st.SnapshotForTurn(ctx, "scene-1", []string{"u-1"}, "fast_natural")
	if err != nil || snap != nil {
		t.Fatalf("expected nil snapshot on empty scene, got %v err=%v", snap, err)
	}

	nan := math.NaN()
	if _, err := st.AdminPatchPerson(ctx, PersonPatch{SceneID: "scene-1", PersonID: "u-1", Familiarity: &nan}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("NaN familiarity must fail with ErrInvalidInput, got %v", err)
	}
	posInf := math.Inf(1)
	if _, err := st.AdminPatchPerson(ctx, PersonPatch{SceneID: "scene-1", PersonID: "u-1", Warmth: &posInf}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Inf warmth must fail with ErrInvalidInput, got %v", err)
	}

	const workers = 12
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			err := st.RecordConfirmedInteraction(ctx, InteractionObservation{
				SceneID:          "scene-1",
				TurnID:           "turn-99",
				SpeakerID:        "u-1",
				DisplayName:      "Alice",
				MessageID:        "m-loop",
				Text:             "哈哈哈下次一起去吃火锅吗？",
				OpenLoopSummary:  "下次一起去吃火锅吗？",
				FamiliarityDelta: 2.0,
				WarmthDelta:      1.0,
				DisplacedExcerpts: []DisplacedMessage{{
					MessageID: "m-old-1",
					Speaker:   "Alice",
					Excerpt:   "上周约好周五讨论新架构",
				}},
				ActiveSpeakerLabels: []string{"Alice"},
				ObservedAt:          time.Date(2026, 12, 1, 10, 0, idx, 0, time.UTC),
			})
			if err != nil {
				t.Errorf("concurrent RecordConfirmedInteraction failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	got, err := st.Get(ctx, "scene-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.People) != 1 || got.People[0].InteractionCount != workers || got.People[0].LastTurnID != "turn-99" {
		t.Fatalf("lost concurrent interaction updates: %+v", got.People)
	}
	if got.EpisodeAnchor == nil || got.EpisodeAnchor.Summary == "" || len(got.EpisodeHistory) == 0 {
		t.Fatalf("expected rolling episode anchor history to be populated: %+v", got)
	}

	snap, err = st.SnapshotForTurn(ctx, "scene-1", []string{"u-1"}, "reflective")
	if err != nil || snap == nil {
		t.Fatalf("expected non-nil turn snapshot, err=%v", err)
	}

	if err := st.ScrubRecalledMessage(ctx, "scene-1", "m-loop"); err != nil {
		t.Fatal(err)
	}
	if err := st.ScrubRecalledMessage(ctx, "scene-1", "m-old-1"); err != nil {
		t.Fatal(err)
	}
	afterRecall, err := st.Get(ctx, "scene-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(afterRecall.OpenLoops) != 0 || afterRecall.EpisodeAnchor != nil {
		t.Fatalf("recalled message material lingered: loops=%+v anchor=%+v", afterRecall.OpenLoops, afterRecall.EpisodeAnchor)
	}
}
