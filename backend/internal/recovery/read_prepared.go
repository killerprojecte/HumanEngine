package recovery

import (
	"context"
	"database/sql"
	"errors"
)

type workspaceRepin struct{}

// WithWorkspaceRepin opts one replay-safe workspace projection into an
// extra optimistic pass. Never wrap an entire request or a mutation.
func WithWorkspaceRepin(ctx context.Context) context.Context {
	return context.WithValue(ctx, workspaceRepin{}, true)
}

// PublishPrepared is only for pure, synchronous projections. It may recompute
// once under the ordinary fence, plus one earlier unlocked pass for explicit
// workspace reads. Only emit can publish and it is never retried.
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

// preparedView checks whether private bytes can be reused on a fresh pin.
// A miss without an error permits recomputation, never publication.
type preparedView func(*sql.Conn, Gate) (body []byte, reuse bool, err error)

// prepareLocked consumes the private authority lock. A current prior view
// finishes at this fence (nil continuation). Otherwise keep only the approved
// main WAL pin for the next projection, releasing both sidecar and mutex.
func (r *ReadPublisher) prepareLocked(ctx context.Context, conn *sql.Conn, project func(*sql.Conn, Gate) ([]byte, error), clock *preparedClock, prior preparedView, emit func([]byte) error) (_ preparedView, err error) {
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
		return a.withPublication(ctx, func(head Head) (err error) {
			if e := beginOwned(ctx, conn, "BEGIN"); e != nil {
				return e
			}
			pinned = true
			gate, e := a.snapshotGate(ctx, conn, head)
			if e != nil {
				return e
			}
			if prior != nil {
				body, reusable, e := prior(conn, gate)
				if e != nil {
					return e
				}
				if reusable {
					// As in publishLocked, close main before releasing authority.
					pinned = false
					defer func() { err = errors.Join(err, rollbackOwned(conn)) }()
					return a.enqueueLocked(ctx, conn, head, gate, body, emit)
				}
			}
			observed, audit = gate, a.stamp
			origin = r.originAuthority.local.Load()
			return conn.QueryRowContext(ctx, "PRAGMA main.data_version").Scan(&version)
		})
	}()
	if err != nil || !pinned {
		return nil, err
	}
	body, err := project(conn, observed)
	if err != nil {
		return nil, err
	}
	return func(current *sql.Conn, gate Gate) ([]byte, bool, error) {
		// Compare two separately pinned WAL views on the SAME physical
		// connection. The cookie detects main-only writes, never authorizes
		// output. Refuse a changed audit even if a head was restored (ABA).
		if gate != observed || a.stamp != audit {
			// An independently validated, ACKed local append can only
			// invalidate old bytes. Reproject at the new head. A
			// foreign change breaks the writer's contiguous audit run.
			currentRun := r.originAuthority.local.Load()
			if origin != nil && currentRun != nil && origin.audit == currentRun.audit &&
				origin.head == observed.Head && currentRun.head == gate.Head &&
				gate.Head.InstanceID == observed.Head.InstanceID && gate.Head.Sequence > observed.Head.Sequence &&
				gate.MinimumReader >= observed.MinimumReader {
				return nil, false, nil
			}
			return nil, false, ErrPublicationHeadChanged
		}
		var fresh int64
		if e := current.QueryRowContext(ctx, "PRAGMA main.data_version").Scan(&fresh); e != nil {
			return nil, false, e
		}
		if fresh != version {
			return nil, false, nil
		}
		ok, e := clock.valid(ctx, current, false)
		if e != nil {
			return nil, false, e
		}
		if !ok {
			return nil, false, nil
		}
		return body, true, nil
	}, nil
}
