// Package memoryread implements the fixed authorized listing, not MemoryService
// lifecycle refresh or legacy revision capture. Callers must complete those
// distinct write phases before entering this read.
package memoryread

import (
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertionauthority"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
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
	return s.list(input, nil)
}

// ListWithProofs hands off already-current evidence along the exact same
// authorization path without a second read of mutable evidence.
func (s *Service) ListWithProofs(input Input, visit func(*assertions.Object, []any)) ([]*assertions.Object, error) {
	return s.list(input, visit)
}

func (s *Service) list(input Input, visit func(*assertions.Object, []any)) ([]*assertions.Object, error) {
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
		const batch = 96
		prime := visit != nil && r.UsesPinnedRead()
		for i, record := range rows {
			if prime && i%batch == 0 {
				primeVisibleRecordProofs(a, rows[i:min(i+batch, len(rows))])
			}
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
		// Source filter completes before any sanitize call.
		for i, record := range eligible {
			if prime && i%batch == 0 && len(rows) > batch {
				primeVisibleRecordProofs(a, eligible[i:min(i+batch, len(eligible))])
			}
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

// Prefetch only immutable raw inputs. Do not change qualification, proof
// traversal, order or when sanitize happens relative to the filter.
func primeVisibleRecordProofs(a *assertionauthority.Authority, rows []*assertions.Object) {
	ids := make([]string, 0, len(rows))
	for _, record := range rows {
		lineage, _ := record.Get("lineageStatus")
		id, _ := record.Get("id")
		if id, ok := id.(string); lineage == "verified" && ok && id != "" {
			if _, err := jsjson.UTF8Text(id); err == nil {
				ids = append(ids, id)
			}
		}
	}
	a.PrimeDirectoryProofs(ids)
}
