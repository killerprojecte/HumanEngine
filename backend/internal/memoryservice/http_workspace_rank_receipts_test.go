package memoryservice

import (
	"context"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestWorkspaceRankedReferencesRequalifyAndImportLegacy(t *testing.T) {
	for _, scenario := range []string{"captured_in_ranking", "legacy_writer_fallback"} {
		t.Run(scenario, func(t *testing.T) {
			checkWorkspaceRankedRefs(t, scenario == "legacy_writer_fallback")
		})
	}
}

func checkWorkspaceRankedRefs(t *testing.T, legacy bool) {
	s, f := serviceSetup(t)
	ctx := t.Context()
	current, err := s.Create(ctx, parseObject(t, `{"scope":{"kind":"scene","sceneId":"s"},"kind":"experience","content":"currently qualified","sources":[]}`))
	exposureMust(t, err)
	victim := text(current, "id")
	survivor := "legacy-workspace"
	if legacy {
		_, err = f.main.Exec(`INSERT INTO memories(id,scope_key,content,fingerprint,value) VALUES(
		'legacy-workspace','scene:s','legacy needs import','legacy-workspace-fp',
		'{"id":"legacy-workspace","scope":{"kind":"scene","sceneId":"s"},"kind":"experience","content":"legacy needs import","sources":[],"origin":"manual","importance":"medium","confidence":1,"locked":false,"status":"active","learnedAt":"2020-01-01T00:00:00Z"}')`)
		exposureMust(t, err)
	} else {
		kept, err := s.Create(ctx, parseObject(t, `{"scope":{"kind":"scene","sceneId":"s"},"kind":"experience","content":"stays qualified","sources":[]}`))
		exposureMust(t, err)
		survivor = text(kept, "id")
	}
	p, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	exposureMust(t, err)
	defer p.CloseAndWait(context.Background())
	d := s.d
	d.ReadPublisher = p
	s, err = New(d)
	exposureMust(t, err)
	input := EpisodesQuery{SceneID: "s"}
	read := s.readCurrentPlans
	s.readCurrentPlans = func(ctx context.Context, fn func(*commitments.ReadService) error) error {
		// The rank and initial capture have already completed. A removal
		// here must not let either an old reference or its body escape.
		_, err := f.main.ExecContext(ctx, "DELETE FROM memories WHERE id=?", victim)
		if err != nil {
			return err
		}
		return read(ctx, fn)
	}
	out, err := s.prepareWorkspaceCandidates(ctx, input, true, false, nil, false)
	exposureMust(t, err)
	if out.assertionsCoverage != "limited" || len(out.assertions) != 1 {
		t.Fatalf("got coverage=%q %d items", out.assertionsCoverage, len(out.assertions))
	}
	if id := text(object(value(object(out.assertions[0]), "ref")), "id"); id != survivor {
		t.Fatalf("returned stale record %q", id)
	}
	var version int
	exposureMust(t, f.main.QueryRow("SELECT version FROM memory_assertion_state WHERE assertion_id=?", survivor).Scan(&version))
	if version != 1 {
		t.Fatalf("survivor has no current revision, got %d", version)
	}
}
