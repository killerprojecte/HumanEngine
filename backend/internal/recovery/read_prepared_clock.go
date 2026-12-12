package recovery

import (
	"context"
	"database/sql"
	"errors"
)

// A clock witness can invalidate an answer, never authorize one. The
// producer must be pure, synchronous and must not retain any SQL handle.
type preparedClock struct {
	locked bool
	check  func(sqlNow float64, final bool) bool
}

func (s *WorkingSetReadSession) GuardPreparedClock(check func(sqlNow float64, final bool) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(); err != nil {
		return err
	}
	if s.clock == nil || s.clock.check != nil || check == nil {
		return errors.New("recovery_prepared_clock_required")
	}
	s.clock.check = check
	return nil
}

func (c *preparedClock) valid(ctx context.Context, conn *sql.Conn, final bool) (bool, error) {
	if c.check == nil {
		return true, nil
	}
	var now float64
	if err := conn.QueryRowContext(ctx, "SELECT julianday('now')").Scan(&now); err != nil {
		return false, err
	}
	return c.check(now, final), ctx.Err()
}
