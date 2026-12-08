package memoryservice

import (
	"context"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertionauthority"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

// LocalCorrection is trusted producer metadata, never a model candidate field.
type LocalCorrection struct {
	Reference
	SceneID, QuoteID, PersonID string
}

func (s *Service) localCorrectionSource(r *assertions.Reader, record *Object, c LocalCorrection) (bool, error) {
	scope := object(value(record, "scope"))
	if text(scope, "kind") != "scene" || text(scope, "sceneId") != c.SceneID || text(scope, "personId") != c.PersonID || text(record, "kind") != "fact" || text(record, "epistemicKind") != "explicit" || text(record, "origin") != "learned" || text(record, "status") != "active" || text(record, "lineageStatus") != "verified" || value(record, "locked") == true {
		return false, nil
	}
	a, err := assertionauthority.New(r, s.d.Authority)
	if err != nil {
		return false, err
	}
	ok, err := a.CurrentApplicable(record)
	if err != nil || !ok {
		return false, err
	}
	clean, err := a.Sanitize(record)
	if err != nil {
		return false, err
	}
	for _, src := range proposalArray(value(clean, "sources")) {
		o := object(src)
		if text(o, "sceneId") == c.SceneID && text(o, "messageId") == c.QuoteID && text(o, "senderId") == c.PersonID {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) FindLocalCorrection(ctx context.Context, scene, quote, person string, matches func(string) bool) (out *LocalCorrection, err error) {
	if err = s.RefreshSupport(ctx); err != nil {
		return nil, err
	}
	err = s.d.Assertions.Read(ctx, func(r *assertions.Reader) error {
		records, err := r.SourceRecords(scene, quote)
		if err != nil {
			return err
		}
		for _, record := range records {
			id := text(record, "id")
			if !matches(text(record, "content")) {
				continue
			}
			c := LocalCorrection{Reference: Reference{ID: id}, SceneID: scene, QuoteID: quote, PersonID: person}
			ok, err := s.localCorrectionSource(r, record, c)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if out != nil && out.ID != id {
				out = nil
				return nil
			}
			state, err := r.State(id)
			if err != nil {
				return err
			}
			if state.Deleted || state.Version == 0 {
				continue
			}
			c.Version, c.DeletionEpoch = state.Version, state.DeletionEpoch
			out = &c
		}
		return nil
	})
	return out, err
}

func (s *Service) currentLocalCorrection(ctx context.Context, tx *assertions.RevisionTxn, c LocalCorrection, input, candidate *Object) (ok bool, err error) {
	if c.ID != text(candidate, "supersedesId") || c.SceneID != text(input, "sceneId") || c.PersonID != text(candidate, "personId") {
		return false, nil
	}
	err = tx.Store.Read(ctx, func(r *assertions.Reader) error {
		state, err := r.State(c.ID)
		if err != nil || state.Deleted || state.Version != c.Version || state.DeletionEpoch != c.DeletionEpoch {
			return err
		}
		record, err := r.Record(c.ID)
		if err != nil {
			return err
		}
		ok, err = s.localCorrectionSource(r, record, c)
		return err
	})
	return ok, err
}
