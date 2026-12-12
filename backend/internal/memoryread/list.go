// Package memoryread implements the fixed authorized listing, not MemoryService
// lifecycle refresh or legacy revision capture. Callers must complete those
// distinct write phases before entering this read.
package memoryread

import (
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertionauthority"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

type Input = assertions.ListRead
type Service struct {
	reader  *assertions.Reader
	options assertionauthority.Options
}

// New borrows one existing verified read scope or active write child. No store,
// connection, SQL callback, or synthetic maintenance hook is accepted here.
func New(reader *assertions.Reader, options assertionauthority.Options) (*Service, error) {
	if reader == nil {
		return nil, errors.New("memory_list_reader_required")
	}
	if e := reader.CheckScope(); e != nil {
		return nil, e
	}
	return &Service{reader, options}, nil
}
func (s *Service) List(input Input) ([]*assertions.Object, error) {
	return s.list(input, nil, nil, true)
}

// ListWithProofs hands off already-current evidence along the exact same
// authorization path without a second read of mutable evidence.
func (s *Service) ListWithProofs(input Input, visit func(*assertions.Object, []any)) ([]*assertions.Object, error) {
	return s.list(input, visit, nil, true)
}

// ScenePersonIDs returns only the directory identity of each applicable record.
// Neither the unsanitized record nor any of its sources leaves the reader.
func (s *Service) ScenePersonIDs(scene string) ([]string, error) {
	rows, err := s.list(Input{SceneID: scene, SceneOnly: true}, nil, nil, false)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		scope, _ := row.Get("scope")
		if o, ok := scope.(*assertions.Object); ok {
			kind, _ := o.Get("kind")
			id, _ := o.Get("sceneId")
			person, _ := o.Get("personId")
			if personID, ok := person.(string); kind == "scene" && id == scene && ok && personID != "" {
				ids = append(ids, personID)
			}
		}
	}
	return ids, nil
}

// ListSelected qualifies the full candidate set, then sanitizes only the
// selection used by the caller. Select must return a subset of the given rows.
func (s *Service) ListSelected(input Input, selectRows func([]*assertions.Object) ([]*assertions.Object, error)) ([]*assertions.Object, error) {
	return s.list(input, nil, selectRows, true)
}

func (s *Service) list(input Input, visit func(*assertions.Object, []any), selectRows func([]*assertions.Object) ([]*assertions.Object, error), sanitize bool) ([]*assertions.Object, error) {
	rows, e := s.reader.MemoryListCandidates(input)
	if e != nil {
		return nil, e
	}
	// The source simulation/person short circuit precedes authority construction.
	if input.Simulation && input.PersonID != "" {
		return rows, nil
	}
	out := []*assertions.Object{}
	e = s.reader.WithSupportReadStatements(func(r *assertions.Reader) error {
		a, e := assertionauthority.New(r, s.options)
		if e != nil {
			return e
		}
		eligible := []*assertions.Object{}
		for _, record := range rows {
			ok, e := a.Supported(record)
			if e != nil {
				return e
			}
			if !ok {
				continue
			}
			ok, e = a.CurrentApplicable(record)
			if e != nil {
				return e
			}
			if ok {
				eligible = append(eligible, record)
			}
		}
		if !sanitize {
			out = eligible
			return nil
		}
		if selectRows != nil {
			eligible, e = selectRows(eligible)
			if e != nil {
				return e
			}
		}
		// Source filter completes before any sanitize call.
		for _, record := range eligible {
			v, proofs, e := a.SanitizeWithProofs(record)
			if e != nil {
				return e
			}
			if visit != nil {
				visit(v, proofs)
			}
			out = append(out, v)
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	return out, nil
}
