package learningowner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
)

// The first two batches are independent of the number of unrelated records.
// HE_INDEX_PROBE_ROWS also exercises a large native SQLite installation without
// contacting any provider; stop just after two actual checkpoint commits.
func TestIndexRebuildCursorAndCheckpoints(t *testing.T) {
	count, _ := strconv.Atoi(os.Getenv("HE_INDEX_PROBE_ROWS"))
	probe := count >= 16
	if !probe {
		count = 9
	}
	o, f := ownerFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network request") })
	state := setRebuildTestModels(t, o, f, "one", true)
	size := 4
	state.selected.model.BatchSize = &size
	insert := func(start, end int) {
		t.Helper()
		_, err := f.main.Exec(`WITH RECURSIVE ids(n) AS (SELECT ? UNION ALL SELECT n+1 FROM ids WHERE n<?)
            INSERT INTO memories SELECT 'm-'||n,'scene:s',NULL,'fixture-'||n,'f-'||n,
            json_object('id','m-'||n,'scope',json_object('kind','scene','sceneId','s'),'origin','manual',
              'content','fixture-'||n,'kind','fact','status','active','confidence',0.8,'importance','medium',
              'sources',json_array(),'learnedAt','2026-01-01T00:00:00.000Z') FROM ids`, start, end)
		if err != nil {
			t.Fatal(err)
		}
	}
	insert(1, count)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease := indexRebuildLease{"job-test", "attempt", "owner"}
	if err := o.indexWriter(ctx, func(ws *recovery.WriteSession) error {
		_, err := o.submitIndexRebuildInSession(ws, nil, state.selected.revision, lease, count)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	called := map[string]bool{}
	calls := 0
	start := time.Now()
	err := o.indexWorkLoop(ctx, lease, state.selected, func() {}, func(_ context.Context, inputs []string) (*providertransport.EmbeddingResult, error) {
		calls++
		elapsed := time.Since(start)
		if !probe || calls <= 3 {
			t.Logf("rows=%d call=%d width=%d elapsed=%s", count, calls, len(inputs), elapsed)
		}
		if calls == 1 && inputs[0] != fmt.Sprintf("fixture-%d", count) {
			t.Fatal("order", inputs)
		}
		if len(inputs) > size || len(inputs) == 0 {
			t.Fatal("batch size", len(inputs))
		}
		if probe && calls == 3 {
			cancel()
			return nil, ctx.Err()
		}
		if !probe && calls == 2 {
			// A committed record changes and a new row arrives behind the
			// cursor. Neither may be skipped or cause a repeat of good vectors.
			insert(10, 10)
			if _, err := f.main.Exec("UPDATE memories SET content='replacement', value=json_set(value,'$.content','replacement') WHERE id='m-9'"); err != nil {
				t.Fatal(err)
			}
		}
		v := make([][]float64, len(inputs))
		for i, input := range inputs {
			if called[input] {
				t.Fatal("duplicate provider input", input)
			}
			called[input] = true
			v[i] = []float64{1, 0}
			if input == "replacement" {
				v[i] = []float64{0, 1}
			}
		}
		return &providertransport.EmbeddingResult{Vectors: v}, nil
	})
	if probe {
		if err != context.Canceled || calls != 3 || indexCount(t, f) != 8 {
			t.Fatalf("probe err=%v calls=%d committed=%d", err, calls, indexCount(t, f))
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	job := mustRebuildTestState(t, o).job
	if len(called) != 11 || !called["fixture-10"] || !called["replacement"] || str(job, "state") != "completed" || get(job, "processed") != float64(10) || get(job, "total") != float64(10) || indexCount(t, f) != 10 {
		t.Fatalf("called=%v job=%v", called, job)
	}
	var v string
	if err := f.main.QueryRow("SELECT hex(embedding) FROM memory_vectors WHERE memory_id='m-9'").Scan(&v); err != nil || v != "000000000000803F" {
		t.Fatalf("stale vector: %s, %v", v, err)
	}
}

// A blocked database checkout must not own the task mutex. Close can cancel an
// admission that never obtained a writer without first releasing that writer.
func TestIndexCloseCancelsBlockedAdmission(t *testing.T) {
	o, f := ownerFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	state := setRebuildTestModels(t, o, f, "one", true)
	conn, err := f.main.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waited := f.main.Stats().WaitCount
	result := make(chan error, 1)
	go func() {
		_, err := o.dispatchIndexWork(t.Context(), nil, state.selected.revision, false, false, rebuildTestRouter(o, scheduler.NewModelScheduler()))
		result <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for f.main.Stats().WaitCount == waited {
		if ctx.Err() != nil {
			t.Fatal("admission never requested the held writer")
		}
		time.Sleep(time.Millisecond)
	}
	closed := make(chan error, 1)
	go func() { closed <- o.closeIndexWork(ctx) }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("shutdown held behind admission")
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal("admission did not cancel", err)
	}
}

// The text projection deliberately replaces unpaired UTF-16 units. Durable
// checkpoint identity is based on the original JS string, not that projection.
func TestIndexCheckpointPreservesJSString(t *testing.T) {
	o, f := ownerFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	state := setRebuildTestModels(t, o, f, "one", true)
	const raw = `{"id":"m","scope":{"kind":"scene","sceneId":"s"},"kind":"fact","status":"active","origin":"manual","content":"\ud800"}`
	original := str(parseObject(t, raw), "content")
	if _, err := f.main.Exec("INSERT INTO memories VALUES('m','scene:s',NULL,?,'fixture',?)", "\ufffd", raw); err != nil {
		t.Fatal(err)
	}
	lease := indexRebuildLease{"utf16", "attempt", "owner"}
	if err := o.indexWriter(t.Context(), func(ws *recovery.WriteSession) error {
		_, err := o.submitIndexRebuildInSession(ws, nil, state.selected.revision, lease, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err := o.indexWorkLoop(t.Context(), lease, state.selected, func() {}, func(_ context.Context, text []string) (*providertransport.EmbeddingResult, error) {
		calls++
		if calls != 1 || len(text) != 1 || text[0] != original {
			return nil, errors.New("repeated or lossy dispatch")
		}
		return &providertransport.EmbeddingResult{Vectors: [][]float64{{1, 0}}}, nil
	})
	if err != nil || calls != 1 || str(mustRebuildTestState(t, o).job, "state") != "completed" {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
