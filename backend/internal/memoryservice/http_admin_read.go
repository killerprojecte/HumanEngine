package memoryservice

import (
	"context"
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

type AdminRead struct {
	memory   *Service
	prepared func(context.Context, func(*assertions.Reader) ([]byte, error), func([]byte) error) error
	publish  func(context.Context, func(*assertions.Reader) ([]byte, error), func([]byte) error) error
}

func (s *Service) BindAdminRead(publisher *recovery.ReadPublisher) (*AdminRead, error) {
	publish, err := s.d.Assertions.BindPublishedRead(publisher)
	if err != nil {
		return nil, err
	}
	prepared, err := s.d.Assertions.BindPreparedRead(publisher)
	if err != nil {
		return nil, err
	}
	return &AdminRead{memory: s, publish: publish, prepared: prepared}, nil
}

// adminRecords preserves storage order and the source's eager map: all rows
// are decoded before filtering internal records and adding revision metadata.
func adminRecords(r *assertions.Reader) ([]any, error) {
	rows, err := r.All()
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		record, ok := row.(*Object)
		if !ok {
			return nil, errors.New("assertion_record_object_required")
		}
		if truthy(value(record, "internalUse")) {
			continue
		}
		id, ok := value(record, "id").(string)
		if !ok {
			return nil, errors.New("assertion_record_id_required")
		}
		ids = append(ids, id)
		out = append(out, record)
	}
	// Keep eager validation for every non-internal row, including those
	// outside the selected page. Use the same verified read publication.
	states, err := r.AdminStates(ids)
	if err != nil {
		return nil, err
	}
	for i, row := range out {
		if err := setAdminRevision(row.(*Object), states[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PublishList materializes the admin-only body under one recovery publication.
func (a *AdminRead) PublishList(ctx context.Context, emit func([]byte) error) (bool, error) {
	return a.publishBody(ctx, func(r *assertions.Reader) ([]byte, error) {
		records, err := adminRecords(r)
		if err != nil {
			return nil, err
		}
		return jsjson.Marshal(records)
	}, emit)
}

func (a *AdminRead) publishBody(ctx context.Context, read func(*assertions.Reader) ([]byte, error), emit func([]byte) error) (readStarted bool, err error) {
	err = a.publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		readStarted = true
		return read(r)
	}, emit)
	return
}
