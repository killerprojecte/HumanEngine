package recovery

import (
	"context"
	"database/sql"
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/quiescence"
	"github.com/killerprojecte/HumanEngine/backend/internal/storage"
	"sync"
)

// ReadPublisher isolates HTTP snapshot checkout and the authority verification
// connection from the application's writer pool/mutex. It does NOT bypass the
// publication fence or treat an old head as reusable authorization. Authority
// changes still invalidate the verification cache and may require a full audit.
type ReadPublisher struct {
	originMain      *sql.DB
	originAuthority *Authority
	main            *sql.DB
	authority       *Authority
	work            quiescence.Group
	finish          sync.Once
	closeErr        error
}

func NewReadPublisher(ctx context.Context, main *sql.DB, authority *Authority) (*ReadPublisher, error) {
	return NewReadPublisherWithInitializer(ctx, main, authority, nil)
}

// NewReadPublisherWithInitializer attaches a pool-private physical connection
// hook. It does not change publication fences, admission, or writer ownership.
func NewReadPublisherWithInitializer(ctx context.Context, main *sql.DB, authority *Authority, initialize storage.ConnectionInitializer) (*ReadPublisher, error) {
	if main == nil || authority == nil {
		return nil, errors.New("recovery_read_owner_required")
	}
	rows, err := main.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return nil, err
	}
	path := ""
	for rows.Next() {
		var seq int
		var name, file string
		if err = rows.Scan(&seq, &name, &file); err != nil {
			break
		}
		if name == "main" {
			path = file
		}
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, errors.New("recovery_read_disk_owner_required")
	}
	readMain, err := storage.OpenExistingInitialized(path, false, initialize)
	if err != nil {
		return nil, err
	}
	readAuthority, err := Open(ctx, authority.path)
	if err != nil {
		readMain.Close()
		return nil, err
	}
	readAuthority.origin = authority
	r := &ReadPublisher{originMain: main, originAuthority: authority, main: readMain, authority: readAuthority}
	// Verify exact path/gate/head binding before exposure. No successful read
	// permissions survive this transaction; every Publish repeats current checks.
	err = r.Publish(ctx, func(*sql.Conn) ([]byte, error) { return nil, nil }, func([]byte) error { return nil })
	if err != nil {
		r.CloseAndWait(context.Background())
		return nil, err
	}
	return r, nil
}
func (r *ReadPublisher) OwnedBy(main *sql.DB, authority *Authority) bool {
	return r != nil && r.originMain == main && r.originAuthority == authority
}
func (r *ReadPublisher) Publish(ctx context.Context, read func(*sql.Conn) ([]byte, error), emit func([]byte) error) error {
	return r.PublishWithGate(ctx, func(conn *sql.Conn, _ Gate) ([]byte, error) {
		return read(conn)
	}, emit)
}

// PublishWithGate passes the verified gate from the projection's own WAL snapshot.
// Each publication still checks the current authority and validates again before emit.
func (r *ReadPublisher) PublishWithGate(ctx context.Context, read func(*sql.Conn, Gate) ([]byte, error), emit func([]byte) error) error {
	return r.publish(ctx, read, emit, nil)
}

func (r *ReadPublisher) publish(ctx context.Context, read func(*sql.Conn, Gate) ([]byte, error), emit func([]byte) error, clock *preparedClock) error {
	done, ok := r.work.Start()
	if !ok {
		return errors.New("recovery_read_publisher_closed")
	}
	defer done()
	// Only this reader uses its own unbounded read-only pool. Queue before
	// checkout here so a blocked publication cannot pin a connection per waiter.
	// Shared writer pools must still check out first (Authority.publish).
	a := r.authority
	if err := a.mu.LockContext(ctx); err != nil {
		return err
	}
	conn, err := r.main.Conn(ctx)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	defer conn.Close()
	if clock != nil {
		accept := emit
		emit = func(body []byte) error {
			ok, err := clock.valid(ctx, conn, true)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("recovery_publication_clock_changed")
			}
			return accept(body)
		}
	}
	if clock != nil && !clock.locked {
		var view preparedView
		// Keep the same physical connection across *all* WAL snapshots.
		// No retry on callback or cleanup errors. At most two unlocked
		// projections, then the ordinary fenced fallback under churn.
		for pass := 0; pass < 2; pass++ {
			view, err = r.prepareLocked(ctx, conn, read, clock, view, emit)
			if err != nil || view == nil {
				return err
			}
			if err = a.mu.LockContext(ctx); err != nil {
				return err
			}
			if clock.check != nil || ctx.Value(workspaceRepin{}) != true {
				break
			}
		}
		project := read
		read = func(conn *sql.Conn, gate Gate) ([]byte, error) {
			body, ok, err := view(conn, gate)
			if ok || err != nil {
				return body, err
			}
			return project(conn, gate)
		}
	}
	defer a.mu.Unlock()

	return a.publishLocked(ctx, conn, read, emit)
}

// PublishSnapshot runs a read-only projection through a pool belonging to
// this installation. Standalone owners without a reader keep the original
// publication path. Never repeat a projection or emit, including on failure.
func (a *Authority) PublishSnapshot(ctx context.Context, main *sql.DB, reader *ReadPublisher, read func(*sql.Conn) ([]byte, error), emit func([]byte) error) error {
	if reader == nil {
		return a.Publish(ctx, main, read, emit)
	}
	if !reader.OwnedBy(main, a) {
		return errors.New("recovery_read_owner_mismatch")
	}
	started := false
	err := reader.Publish(ctx, func(c *sql.Conn) ([]byte, error) {
		started = true
		return read(c)
	}, emit)
	if err != nil && !started && reader.AwaitLocalIntent(ctx, err) {
		return reader.Publish(ctx, read, emit)
	}
	return err
}

// AwaitLocalIntent is for a read that has not published anything. It
// waits only for this installation's known in-process intent, after the failed
// read has released its connections and authority lock. A crash, foreign writer,
// or unknown divergence is not retried. A caller must revalidate on a new read.
func (r *ReadPublisher) AwaitLocalIntent(ctx context.Context, err error) bool {
	var ahead *authorityHeadAhead
	if !errors.As(err, &ahead) {
		return false
	}
	if ahead.issuer != r.authority || ahead.flight == nil {
		return false
	}
	// A nested read must not wait for its own writer to finish.
	if op, _ := ctx.Value(operationContextKey{}).(*operationContext); op != nil && r.originAuthority.RequireAsyncRoot(ctx, r.originMain) != nil {
		return false
	}
	flight := ahead.flight
	select {
	case <-flight.done:
		return flight.committed && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func (r *ReadPublisher) CloseAndWait(ctx context.Context) error {
	if err := r.work.Wait(ctx); err != nil {
		return err
	}
	r.finish.Do(func() { r.closeErr = errors.Join(r.authority.Close(), r.main.Close()) })
	return r.closeErr
}
