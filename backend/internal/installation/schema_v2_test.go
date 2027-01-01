package installation

import (
	"context"
	"testing"
)

func TestV2RelationalMigrationFromV1ConfigBlobsIsIdempotent(t *testing.T) {
	db, _, _ := fixture(t)
	ctx := context.Background()
	if err := InitializeStoreSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO config(key, value) VALUES
		('identity:ob:s:scene1:ob:u:user7', '{"senderDisplayName":"Alice","senderPlatformId":"10007","senderAvatarUrl":"https://example.com/a.png"}'),
		('social.state:ob:s:scene1', '{"people":[{"personId":"ob:u:user7","displayName":"Alice","familiarity":42.5,"warmth":18.2,"interactionCount":9,"lastInteractionAt":"2026-12-01T00:00:00.000Z","recentTone":"playful"}],"openLoops":[{"id":"loop-1","speakerId":"ob:u:user7","summary":"Follow up on travel plan","sourceMessageId":"msg-1","createdAt":"2026-12-01T00:00:00.000Z"}],"episodeAnchor":{"summary":"Discussed Tokyo itinerary","keyTopics":["Tokyo"],"activeSpeakers":["Alice"],"coveredThroughMessageId":"msg-9","updatedAt":"2026-12-01T00:00:00.000Z"}}')
	`); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if err := InitializeStoreSchema(ctx, db); err != nil {
			t.Fatalf("pass %d failed: %v", pass, err)
		}
	}
	var name, plat string
	if err := db.QueryRowContext(ctx, "SELECT display_name, platform_user_id FROM scene_member_profiles WHERE scene_id='ob:s:scene1' AND person_id='ob:u:user7'").Scan(&name, &plat); err != nil || name != "Alice" || plat != "10007" {
		t.Fatalf("member profile migration mismatch: name=%q plat=%q err=%v", name, plat, err)
	}
	var fam, warmth float64
	if err := db.QueryRowContext(ctx, "SELECT familiarity, warmth FROM social_person_bonds WHERE scene_id='ob:s:scene1' AND person_id='ob:u:user7'").Scan(&fam, &warmth); err != nil || fam != 42.5 || warmth != 18.2 {
		t.Fatalf("social bond migration mismatch: fam=%v warmth=%v err=%v", fam, warmth, err)
	}
	var loopSummary, anchorSummary string
	if err := db.QueryRowContext(ctx, "SELECT summary FROM social_open_loops WHERE scene_id='ob:s:scene1' AND loop_id='loop-1'").Scan(&loopSummary); err != nil || loopSummary != "Follow up on travel plan" {
		t.Fatalf("open loop migration mismatch: %q %v", loopSummary, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT summary FROM social_episode_anchors WHERE scene_id='ob:s:scene1' AND anchor_seq=1").Scan(&anchorSummary); err != nil || anchorSummary != "Discussed Tokyo itinerary" {
		t.Fatalf("anchor migration mismatch: %q %v", anchorSummary, err)
	}
	var leftover int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM config WHERE key LIKE 'social.state:%'").Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("expected legacy social.state blob to be retired, got %d (%v)", leftover, err)
	}
}
