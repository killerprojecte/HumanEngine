package recovery

import (
	"context"
	"database/sql"
	"errors"
)

// PublishPrepared is only for pure, synchronous projections. It may recompute
// once under the ordinary fence. Only emit can publish and it is never retried.
// Close every borrowed row/statement before leaving the first WAL view: an
// unfinished SQLite cursor can otherwise keep a snapshot alive past ROLLBACK.
func (r *ReadPublisher) PublishPrepared(ctx context.Context, project func(*WorkingSetReadSession) ([]byte, error), emit func([]byte) error) error {
	var clock preparedClock
	read := workingSetReadProjection(ctx, func(scope *WorkingSetReadSession) ([]byte, error) {
		clock.check = nil
		scope.clock = &clock
		return project(scope)
	})
	offered, projectFailed := false, false
	publish := func() error {
		return r.publish(ctx, func(c *sql.Conn, _ Gate) ([]byte, error) {
			body, err := read(c)
			projectFailed = err != nil
			return body, err
		}, func(b []byte) error {
			offered = true
			return emit(b)
		}, &clock)
	}
	err := publish()
	// A verified local intent gap may wait for its ACK only after dropping
	// all connections. Neither an adapter error nor a sink failure is replayed.
	if err != nil && !offered && !projectFailed && r.AwaitLocalIntent(ctx, err) {
		clock.locked = true
		return publish()
	}
	return err
}

// prepareLocked consumes the private authority lock. Pin main under the same
// reservation and audit as an ordinary read, but do not hold authority while
// computing. The returned closure only runs under a second full publication.
func (r *ReadPublisher) prepareLocked(ctx context.Context, conn *sql.Conn, project func(*sql.Conn, Gate) ([]byte, error), clock *preparedClock) (_ func(*sql.Conn, Gate) ([]byte, error), err error) {
	a := r.authority
	var observed Gate
	var audit stamp
	var origin *appendRun
	var version int64
	pinned := false
	defer func() {
		if pinned {
			err = errors.Join(err, rollbackOwned(conn))
		}
	}()
	err = func() error {
		defer a.mu.Unlock()
		return a.withPublication(ctx, func(head Head) error {
			if e := beginOwned(ctx, conn, "BEGIN"); e != nil {
				return e
			}
			pinned = true
			gate, e := a.snapshotGate(ctx, conn, head)
			if e != nil {
				return e
			}
			observed, audit = gate, a.stamp
			origin = r.originAuthority.local.Load()
			return conn.QueryRowContext(ctx, "PRAGMA main.data_version").Scan(&version)
		})
	}()
	if err != nil {
		return nil, err
	}
	body, err := project(conn, observed)
	if err != nil {
		return nil, err
	}
	return func(current *sql.Conn, gate Gate) ([]byte, error) {
		// Compare two separately pinned WAL views on the SAME physical
		// connection. The cookie detects main-only writes, never authorizes
		// output. Refuse a changed audit even if a head was restored (ABA).
		if gate != observed || a.stamp != audit {
			// An independently validated, ACKed local append can only
			// invalidate old bytes. Reproject once at the new head. A
			// foreign change breaks the writer's contiguous audit run.
			currentRun := r.originAuthority.local.Load()
			if origin != nil && currentRun != nil && origin.audit == currentRun.audit &&
				origin.head == observed.Head && currentRun.head == gate.Head &&
				gate.Head.InstanceID == observed.Head.InstanceID && gate.Head.Sequence > observed.Head.Sequence &&
				gate.MinimumReader >= observed.MinimumReader {
				return project(current, gate)
			}
			return nil, ErrPublicationHeadChanged
		}
		var fresh int64
		if e := current.QueryRowContext(ctx, "PRAGMA main.data_version").Scan(&fresh); e != nil {
			return nil, e
		}
		if fresh != version {
			return project(current, gate)
		}
		ok, e := clock.valid(ctx, current, false)
		if e != nil {
			return nil, e
		}
		if !ok {
			return project(current, gate)
		}
		return body, nil
	}, nil
}
