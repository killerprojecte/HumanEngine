package memeservice

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestAdminMutationAcknowledgesLatestUsageExactlyOnce(t *testing.T) {
	for _, mode := range []string{"patch", "include", "unrelated-patch", "unrelated-include", "unrelated-plus-usage", "metadata", "metadata-aba", "recall", "unknown", "cancel", "timeout", "emit-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f, s := newTestService(t)
			saveMemeScene(t, f, fields("id", "s", "adapterId", "a", "accountId", "b", "learningEnabled", true))
			c := Context{SceneID: "s"}
			hash := digest([]byte("receipt"))
			id := identity("s", hash)
			a := fields("id", id, "contentHash", hash, "bytes", float64(7), "format", "png", "width", float64(2), "height", float64(2), "frames", float64(1),
				"disabled", false, "analyzed", true, "favorite", false, "available", true, "usageCount", float64(0), "tags", emptyTags(),
				"sources", []any{fields("sceneId", "s", "messageId", "m", "senderId", "p")})
			if err := s.transaction(ctx, func(p *scope) error { return p.write(a) }); err != nil {
				t.Fatal(err)
			}
			patch := fields("tags", emptyTags())
			emitted := 0
			var body string
			interrupted := errors.New("handoff interrupted")
			accept := func(b []byte) error {
				emitted++
				body = string(b)
				if mode == "emit-error" {
					return interrupted
				}
				return nil
			}
			if mode == "emit-error" {
				if err := s.UpdateAndPublish(ctx, id, patch, accept); !errors.Is(err, interrupted) || emitted != 1 {
					t.Fatalf("emit count=%d error=%v", emitted, err)
				}
				got, err := s.AdminGet(ctx, id)
				if err != nil || get(got, "tagRevision") != float64(1) {
					t.Fatalf("replayed write: %v", err)
				}
				return
			}
			// Split the same two production phases to place a committed receipt
			// between mutation and publication without clocks or test-only hooks.
			var h recovery.Head
			var updated *Object
			var err error
			if mode == "include" || mode == "unrelated-include" {
				updated, err = s.adminSetIncluded(ctx, id, true, &h)
			} else {
				updated, err = s.update(ctx, id, patch, &h)
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated-patch" || mode == "unrelated-include" || mode == "unrelated-plus-usage" {
				// An unrelated recall advances the signed head but cannot
				// invalidate an exact current row under the same publication gate.
				ids, e := s.Recall(ctx, "s", "another-message")
				gate, readErr := recovery.ReadGate(ctx, f.main)
				if e != nil || readErr != nil || len(ids) != 0 || gate.Head == h {
					t.Fatalf("unrelated intent failed: %v %v", e, readErr)
				}
				if mode != "unrelated-plus-usage" {
					err = s.publishMutation(ctx, id, updated, h, accept)
					if err != nil || emitted != 1 || body != stringify(updated) {
						t.Fatalf("unrelated write rejected exact row: %v count=%d", err, emitted)
					}
					return
				}
			}
			if err = s.RecordUsage(ctx, c, id); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "metadata", "metadata-aba":
				_, err = s.Update(ctx, id, fields("favorite", true))
				if err == nil && mode == "metadata-aba" {
					_, err = s.Update(ctx, id, fields("favorite", false))
				}
			case "recall":
				_, err = s.Recall(ctx, "s", "m")
			case "unknown":
				_, err = f.main.ExecContext(ctx, "UPDATE main.meme_assets SET value=json_set(value,'$.futureField',1) WHERE id=?", id)
			}
			if err != nil {
				t.Fatal(err)
			}
			publish := ctx
			if mode == "cancel" {
				var stop context.CancelFunc
				publish, stop = context.WithCancel(ctx)
				stop()
			}
			var release func() error
			if mode == "timeout" {
				lease, err := f.main.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				release = lease.Close
				var stop context.CancelFunc
				publish, stop = context.WithTimeout(ctx, 20*time.Millisecond)
				defer stop()
			}
			err = s.publishMutation(publish, id, updated, h, accept)
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled publication: %v", err)
			}
			if mode == "timeout" {
				if e := release(); e != nil {
					t.Fatal(e)
				}
				if !errors.Is(err, context.DeadlineExceeded) || emitted != 0 {
					t.Fatalf("timed out publication: %v count=%d", err, emitted)
				}
			}
			got, readErr := s.AdminGet(ctx, id)
			if mode == "metadata-aba" && !onlyUsageAdvanced(updated, got) {
				t.Fatal("ABA control must restore every non-usage field")
			}
			if readErr != nil || get(got, "tagRevision") != float64(1) || get(got, "usageCount") != float64(1) {
				t.Fatalf("wrong persisted operation: %v", readErr)
			}
			if mode == "patch" || mode == "include" {
				if err != nil || emitted != 1 || body != stringify(got) || body == stringify(updated) {
					t.Fatalf("wrong usage acknowledgement: %v count=%d", err, emitted)
				}
				// The generic exact/file publication contract is intentionally stricter.
				err = s.PublishAsset(ctx, id, updated, []byte("file"), accept)
				if err == nil || emitted != 1 {
					t.Fatal("file path accepted a stale body")
				}
			} else if err == nil || emitted != 0 {
				t.Fatalf("invalid acknowledgement: %v count=%d", err, emitted)
			}
		})
	}
}

func TestOnlyUsageAdvancedIsClosedToUnknownChanges(t *testing.T) {
	before := fields("id", "fixture", "future", fields("usageCount", float64(3)), "usageCount", float64(5), "lastUsedAt", "2026-12-12T06:00:00.000Z")
	after := before.Clone()
	set(after, "usageCount", float64(6))
	if !onlyUsageAdvanced(before, after) {
		t.Fatal("two receipts in the same millisecond")
	}
	for _, change := range []struct {
		key string
		v   any
	}{
		{"usageCount", float64(5)}, {"usageCount", float64(4)}, {"usageCount", 6.5}, {"usageCount", float64(1 << 53)},
		{"usageCount", "6"}, {"lastUsedAt", "2026-12-11T06:00:00.000Z"}, {"lastUsedAt", "bad"}, {"lastUsedAt", "2026-12-12T06:00:00,000Z"}, {"lastUsedAt", nil},
		{"id", "other"}, {"future", fields("usageCount", float64(4))}, {"disabled", false},
	} {
		bad := after.Clone()
		set(bad, change.key, change.v)
		if onlyUsageAdvanced(before, bad) {
			t.Fatalf("accepted change to %s", change.key)
		}
	}
}
