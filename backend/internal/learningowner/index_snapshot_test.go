package learningowner

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelread"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestIndexSearchPublishedAfterEmbedding(t *testing.T) {
	requireLexicalICU(t)
	for _, change := range []string{"writer-held", "generation-changed", "permission-revoked", "evidence-recalled"} {
		t.Run(change, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			o, f := ownerFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 2 {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
			})
			reader, err := recovery.NewReadPublisher(t.Context(), f.main, f.recovery)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.CloseAndWait(context.Background())
			o.d.ReadPublisher = reader
			o.d.Read, err = modelread.NewPublished(f.store, reader)
			if err != nil {
				t.Fatal(err)
			}
			const body = "Practice happens inside the community hall"
			record, err := o.d.Memory.Create(t.Context(), obj("scope", obj("kind", "scene", "sceneId", "s"), "kind", "fact", "content", body, "sources", []any{obj("sceneId", "s", "messageId", "fixture", "senderId", "other")}))
			if err != nil {
				t.Fatal(err)
			}
			if err = o.indexMemory(t.Context(), str(record, "id"), body); err != nil || indexCount(t, f) != 1 {
				t.Fatalf("indexed fixture: %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			done := make(chan struct{})
			var result []*Object
			var searchErr error
			go func() {
				result, searchErr = o.SearchIndexed(ctx, "s", "Which rehearsal location should visitors use?")
				close(done)
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("embedding was not dispatched")
			}
			switch change {
			case "writer-held":
				tx, e := f.main.BeginTx(ctx, nil)
				if e != nil {
					t.Fatal(e)
				}
				defer tx.Rollback()
				_, err = tx.Exec("UPDATE config SET value=value WHERE key='models'")
			case "generation-changed":
				_, err = f.main.Exec("UPDATE config SET value=json_set(value,'$.generationId','different') WHERE key='embedding.active'")
			case "permission-revoked":
				_, err = f.main.Exec("UPDATE scenes SET value=json_set(value,'$.memoryReadRevision',1) WHERE id='s'")
			case "evidence-recalled":
				_, err = f.main.Exec("INSERT INTO recall_tombstones VALUES('s','fixture','2026-01-01T00:00:00.000Z')")
			}
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			close(release)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("lookup stalled behind writer")
			}
			t.Logf("post-embedding read: %s", time.Since(start))
			if calls.Load() != 2 {
				t.Fatalf("unexpected calls: %d", calls.Load())
			}
			if change == "writer-held" {
				if searchErr != nil || len(result) != 1 || str(result[0], "content") != body {
					t.Fatalf("lost semantic match: %v %v", result, searchErr)
				}
			} else if len(result) != 0 {
				t.Fatal("published a stale semantic result", result)
			}
		})
	}
}
