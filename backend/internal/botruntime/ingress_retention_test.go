package botruntime

import (
	"context"
	"strconv"
	"testing"
)

func TestIngressRebuildPreservesPublishedHistory(t *testing.T) {
	r, authority, _ := testRuntime(t, ModelFunc(func(context.Context, ModelRequest, func(Completion, error)) {
		t.Error("unexpected model")
	}))
	scene := fixtureScene(false)
	scene.ParticipationEnabled = false
	scene.LearningEnabled = false
	scene.ProactiveEnabled = false
	var previous *sceneView
	for i := 0; i < 520; i++ {
		if _, err := r.IngestScene(t.Context(), scene, fixtureMessage(scene.ID, strconv.Itoa(i), "synthetic text"), false); err != nil {
			t.Fatal(err)
		}
		if i == 499 {
			previous = r.state(scene.ID).view.Load()
		}
	}
	for _, tt := range []struct {
		view  *sceneView
		start int
	}{{previous, 0}, {r.state(scene.ID).view.Load(), 20}} {
		rows, records := bodyRows(tt.view.history), bodyRecords(tt.view.history)
		if len(rows) != 500 || len(records) != len(rows) || tt.view.earliest != fixtureEpoch {
			t.Fatalf("history len=%d records=%d earliest=%v", len(rows), len(records), tt.view.earliest)
		}
		for i, body := range rows {
			if idOf(body) != strconv.Itoa(tt.start+i) || records[i].body != body {
				t.Fatalf("history order or record identity changed at %d", i)
			}
		}
	}
	if authority.writes != 520 {
		t.Fatalf("source observations=%d", authority.writes)
	}
}

// A test authority isolates active-scene retention costs from SQLite and transport.
func BenchmarkIngressAtMessageRetentionLimit(b *testing.B) {
	r, base, _ := testRuntime(b, ModelFunc(func(context.Context, ModelRequest, func(Completion, error)) { b.Error("unexpected model") }))
	scene := fixtureScene(false)
	scene.ParticipationEnabled = false
	scene.LearningEnabled = false
	scene.ProactiveEnabled = false
	if err := r.RegisterScene(scene); err != nil {
		b.Fatal(err)
	}
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := strconv.Itoa(i)
		if _, err := r.IngestScene(ctx, scene, fixtureMessage(scene.ID, id, "synthetic text"), false); err != nil {
			b.Fatal(err)
		}
		if i >= 501 {
			delete(base.records, scene.ID+"|"+strconv.Itoa(i-501))
			delete(base.revision, scene.ID+"|"+strconv.Itoa(i-501))
		}
	}
	b.StopTimer()
	if base.writes != b.N {
		b.Fatal(base.writes)
	}
}
