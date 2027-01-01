package socialstate

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
)

func openTestSocialStore(t *testing.T) (*Store, func()) {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	inst, err := installation.Open(ctx, installation.Options{
		Database:           filepath.Join(dir, "humanengine.sqlite"),
		AuthorityDirectory: filepath.Join(dir, "authority"),
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewStore(inst.DB, inst.Authority, nil)
	if err != nil {
		_ = inst.Close()
		t.Fatal(err)
	}
	return st, func() { _ = inst.Close() }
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
