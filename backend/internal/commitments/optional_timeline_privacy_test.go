package commitments

import (
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func seedOrdinaryOptionalTimeline(t *testing.T, s *Store, id string, recorded bool) error {
	t.Helper()
	const at = "2026-10-28T12:00:00.000Z"
	const scene = "scene"
	v := float64(1)
	ref := obj("id", id, "version", v, "deletionEpoch", float64(0))
	head := obj("id", id, "sceneId", scene, "latestVersion", v, "activeVersion", nil,
		"everActivatedVersion", nil, "everTerminal", nil, "deletionEpoch", float64(0), "mutationVersion", v, "deleted", false)
	terms := obj("kind", "plan", "title", "Review the test schedule", "participantIds", []any{"person"},
		"temporalScope", "future", "polarity", "positive", "modality", "asserted", "conditions", []any{})
	source := obj("sceneId", scene, "messageId", "proposal-"+id, "senderId", "person")
	proof := obj("proofId", "proof-"+id, "sources", []any{source}, "parents", []any{}, "parentReferences", []any{})
	backing := obj("id", "assertion-"+id, "version", v, "deletionEpoch", float64(0))
	fingerprint, e := BackingFingerprint(obj("id", "assertion-"+id, "scope", obj("kind", "scene", "sceneId", scene, "personId", "person"),
		"content", "Review the test schedule", "kind", "fact"))
	if e != nil {
		return e
	}
	evidence := []any{obj("kind", "proposal", "backing", backing, "backingFingerprint", fingerprint, "proofs", []any{proof})}
	revision := obj("ref", ref, "sceneId", scene, "terms", terms, "recordedAt", at, "evidence", evidence, "requiredProposalGroups", []any{})
	if e = s.Put(head, revision); e != nil || !recorded {
		return e
	}
	termsHash, e := TemporalHash(terms)
	if e != nil {
		return e
	}
	state := obj("ref", ref, "mutationVersion", v, "sceneId", scene, "termsHash", termsHash, "termsRecordedAt", at,
		"confirmation", "proposed", "lifecycle", "pending", "qualification", "declared_not_verified", "sourceBodyCoverage", "unavailable", "changed", false,
		"confirmedParticipantIds", []any{}, "missingParticipantIds", []any{"person"},
		"completedParticipantIds", []any{}, "cancelledParticipantIds", []any{},
		"evidence", evidence, "requiredProposalGroups", []any{})
	timeline, e := AppendTimeline(nil, obj("schemaVersion", v, "id", id, "sceneId", scene,
		"mutationVersion", v, "recordedAt", at, "reason", "propose", "head", head, "states", []any{state}), s.options.DateParser)
	if e != nil {
		return e
	}
	return s.ReplaceTimeline(id, timeline)
}

// Regular requalification with no matching transition is a no-op for an
// ordinary retained plan, whether historical timeline storage exists or not.
func TestRequalifyOptionalTimelineNoChange(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
		modern bool
	}{
		{"no-temporal-schema", true, false},
		{"mixed-recorded-and-legacy", true, true},
		{"recorded-history", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			must(t, f.store.Initialize(ctx))
			must(t, f.store.Transaction(ctx, func(s *Store) error {
				if tc.modern {
					if e := seedOrdinaryOptionalTimeline(t, s, "recorded-plan", true); e != nil {
						return e
					}
				}
				if tc.legacy {
					return seedOrdinaryOptionalTimeline(t, s, "legacy-plan", false)
				}
				return nil
			}))
			must(t, f.store.Read(ctx, func(r *Reader) error {
				hasSchema, e := r.temporalExists()
				if e != nil {
					return e
				}
				if hasSchema != tc.modern {
					t.Fatal("wrong temporal schema prestate")
				}
				for id, present := range map[string]bool{"legacy-plan": tc.legacy, "recorded-plan": tc.modern} {
					if !present {
						continue
					}
					rev, e := r.Revision(id, 1)
					if e != nil {
						return e
					}
					timeline, e := r.Timeline(id)
					if e != nil {
						return e
					}
					if rev == nil || (timeline != nil) != (id == "recorded-plan") {
						t.Fatalf("wrong healthy retained prestate for %s", id)
					}
				}
				return nil
			}))
			before := stringify(t, tableValue(t, f))
			gate, e := recovery.ReadGate(ctx, f.main)
			must(t, e)
			head, e := f.ledger.Head(ctx)
			must(t, e)

			resolverCalls := 0
			must(t, f.store.Transaction(ctx, func(s *Store) error {
				p, e := NewPrivacyService(s, f.service.owners)
				if e != nil {
					return e
				}
				return p.Requalify(Context{SceneID: "scene"}, nil, func(Context, *Object) (*Candidate, error) {
					resolverCalls++
					return nil, nil
				})
			}))
			afterGate, e := recovery.ReadGate(ctx, f.main)
			must(t, e)
			afterHead, e := f.ledger.Head(ctx)
			must(t, e)
			if stringify(t, tableValue(t, f)) != before || gate != afterGate || head != afterHead || afterGate.Head != afterHead ||
				resolverCalls != 0 || len(f.events) != 0 {
				t.Fatal("unchanged requalification wrote rows, appended an intent, or invoked a mutation/qualification callback")
			}
		})
	}
}
