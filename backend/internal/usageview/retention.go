package usageview

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/usagehours"
)

// Retention only moves already-committed accounting rows. The physical
// policy drain still owns every paid event and model-call observation.
type Retention struct {
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
}

const maintenanceBatch = 128
const oldestEvents = "rowid IN (SELECT rowid FROM model_usage_events WHERE at < ? ORDER BY at LIMIT ?)"

func compactBatch(ctx context.Context, tx *sql.Tx, cutoff string) (bool, error) {
	if _, err := tx.ExecContext(ctx, compactUsage, cutoff, maintenanceBatch); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM model_usage_events WHERE "+oldestEvents, cutoff, maintenanceBatch)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == maintenanceBatch, err
}

func (s *Writer) compact(ctx context.Context) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	more, err := compactBatch(ctx, tx, s.now().UTC().AddDate(0, 0, -90).Format(time.DateOnly))
	if err != nil {
		return false, err
	}
	return more, tx.Commit()
}

// StartRetention is installed once before admission. Work is resumable
// after shutdown, with no uncommitted event buffered in this goroutine.
func (s *Writer) StartRetention(prune func(context.Context) (bool, error), report func(error), extra ...func(context.Context) (bool, error)) *Retention {
	ctx, cancel := context.WithCancel(context.Background())
	owner := &Retention{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
	s.retention = owner
	measures := strings.TrimPrefix(rawUsageAfterDay, "model_id,provider_id,api_model,role,")
	backfill := func(ctx context.Context) (bool, error) {
		return usagehours.Backfill(ctx, s.db, measures, 256)
	}
	work := append([]func(context.Context) (bool, error){}, extra...)
	work = append(work, s.compact, prune, backfill)
	go func() {
		defer close(owner.done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-owner.wake:
			}
			waits := s.db.Stats().WaitCount
			for _, batch := range work {
				for {
					more, err := batch(ctx)
					if ctx.Err() != nil {
						return
					}
					if err != nil {
						if !errors.Is(err, context.Canceled) {
							report(err)
						}
						// Retry persisted maintenance on the next successful
						// record. Never resend the physical model request.
						s.mu.Lock()
						s.compactedDay = ""
						s.mu.Unlock()
						break
					}
					if !more {
						break
					}
					// Let queued foreground work drain when this pool sees contention.
					pause := time.Millisecond
					if n := s.db.Stats().WaitCount; n > waits {
						waits = n
						pause = 3 * time.Millisecond
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(pause):
					}
				}
			}
		}
	}()
	owner.Request()
	return owner
}

func (m *Retention) Request() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}
func (m *Retention) CloseAndWait(ctx context.Context) error {
	m.cancel()
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
