package learningowner

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"weak"

	"github.com/mattn/go-sqlite3"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// IndexAdminRead applies local maintenance before publishing a snapshot. It
// never opens a provider or launches rebuild work.
type IndexAdminRead func(context.Context, func([]byte) error) (bool, error)

// Only counts are reusable. Neither the job (in particular its lease), model
// selection, nor authority admission are cached. PRAGMA data_version can only
// be compared on the *same physical connection*. A replacement, any other
// connection's commit, a local change, or a different gate invalidates a hit.
type indexCountStamp struct {
	conn          weak.Pointer[sqlite3.SQLiteConn]
	data, changes int64
	gate          recovery.Gate
	space         string
}
type indexCounts struct {
	stamp                                                   indexCountStamp
	eligible, indexed, retainedGenerations, retainedVectors int
}

func indexStamp(ctx context.Context, conn *sql.Conn, gate recovery.Gate, space string) (stamp indexCountStamp, err error) {
	stamp.gate, stamp.space = gate, space
	err = conn.Raw(func(native any) error {
		handle, ok := native.(*sqlite3.SQLiteConn)
		if !ok {
			return errors.New("recovery_sqlite_driver_required")
		}
		stamp.conn = weak.Make(handle)
		return nil
	})
	if err != nil {
		return
	}
	if err = conn.QueryRowContext(ctx, "PRAGMA main.data_version").Scan(&stamp.data); err != nil {
		return
	}
	err = conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&stamp.changes)
	return
}

func (o *Owner) BindIndexAdminRead(publisher *recovery.ReadPublisher, schemas *contract.Schemas) (IndexAdminRead, error) {
	if !publisher.OwnedBy(o.d.Main, o.d.Authority) {
		return nil, errors.New("embedding_index_read_binding")
	}
	var cache atomic.Pointer[indexCounts]
	return func(ctx context.Context, emit func([]byte) error) (bool, error) {
		started := false
		for {
			var expired, stale bool
			var counts *indexCounts
			err := publisher.PublishWithGate(ctx, func(conn *sql.Conn, gate recovery.Gate) ([]byte, error) {
				started = true
				state, models, err := readIndexValues(func(q string, args ...any) (indexRows, error) { return conn.QueryContext(ctx, q, args...) })
				if err != nil {
					return nil, err
				}
				expired = o.indexLeaseExpired(state.job)
				if expired {
					return nil, nil
				}
				var body []byte
				body, counts, stale, err = o.indexStatus(ctx, conn, gate, schemas, state, models, cache.Load())
				return body, err
			}, func(body []byte) error {
				if expired || stale {
					return nil
				}
				cache.Store(counts)
				return emit(body)
			})
			if err != nil || (!expired && !stale) {
				return started, err
			}
			// A real transition must still persist before the GET returns.
			// Never upgrade an open read snapshot to a writer. Recheck the
			// lease/proofs inside their normal writer and publish afresh.
			if expired {
				err = o.indexWriter(ctx, func(ws *recovery.WriteSession) error {
					job, err := indexJobInSession(ws)
					if err != nil {
						return err
					}
					return o.expireIndexLease(ws, job)
				})
			} else {
				err = o.d.Memory.RefreshSupport(ctx)
			}
			if err != nil {
				return started, err
			}
		}
	}, nil
}

func (o *Owner) withAssertionReader(ctx context.Context, conn *sql.Conn, fn func(*assertions.Reader) error) error {
	active := true
	defer func() { active = false }()
	reader, err := o.d.Assertions.BorrowReader(func() error {
		if !active {
			return sql.ErrTxDone
		}
		return ctx.Err()
	}, func(q string, args ...any) (assertions.Rows, error) {
		return conn.QueryContext(ctx, q, args...)
	}, func(q string) (assertions.PreparedRead, error) {
		statement, err := conn.PrepareContext(ctx, q)
		return indexStatement{ctx, statement}, err
	})
	if err != nil {
		return err
	}
	return fn(reader)
}

func (o *Owner) indexStatus(ctx context.Context, conn *sql.Conn, gate recovery.Gate, schemas *contract.Schemas, state indexState, models []byte, cache *indexCounts) ([]byte, *indexCounts, bool, error) {
	// TypeScript reads persisted models through ModelConfigSchema; invalid
	// configuration presents as unconfigured without dropping the active/job.
	if models != nil {
		if config, err := schemas.ParseOrdered("ModelConfig", models); err == nil {
			state.selected, _ = selectEncoder(config)
		}
	}
	status := "unconfigured"
	if state.selected != nil {
		status = "needs_rebuild"
	}
	space := ""
	if indexUsable(state, state.active) {
		status = "ready"
		space = str(state.active, "spaceId")
	}
	stamp, err := indexStamp(ctx, conn, gate, space)
	if err != nil {
		return nil, nil, false, err
	}
	var stale bool
	counts := cache
	err = o.withAssertionReader(ctx, conn, func(reader *assertions.Reader) error {
		if err := reader.AssertReady(); err != nil {
			return err
		}
		if counts != nil && counts.stamp == stamp {
			return nil
		}
		counts = &indexCounts{stamp: stamp}
		var err error
		counts.eligible, counts.indexed, stale, err = o.d.Memory.IndexCoverage(reader, space)
		if err != nil || stale {
			return err
		}
		const generations = "json_extract(s.value,'$.generation') IS NOT NULL"
		return conn.QueryRowContext(ctx, "SELECT "+
			"(SELECT count(*) FROM vector_spaces s WHERE "+generations+"), "+
			"(SELECT count(*) FROM memory_vectors v JOIN vector_spaces s ON s.id=v.space_id WHERE "+generations+")",
		).Scan(&counts.retainedGenerations, &counts.retainedVectors)
	})
	if err != nil || stale {
		return nil, nil, stale, err
	}
	eligible, indexed := counts.eligible, counts.indexed
	retainedGenerations, retainedVectors := counts.retainedGenerations, counts.retainedVectors
	body := obj("state", status)
	if state.active != nil {
		_ = body.Set("active", state.active)
	}
	if s := state.selected; s != nil {
		selected := obj("modelId", s.model.ID, "encoderRevision", s.revision)
		if s.model.Dimensions != nil {
			_ = selected.Set("requestedDimensions", float64(*s.model.Dimensions))
		}
		_ = body.Set("selected", selected)
	}
	if state.job != nil {
		_ = body.Set("job", state.job)
	}
	_ = body.Set("coverage", obj("eligible", float64(eligible), "indexed", float64(indexed), "pending", float64(eligible-indexed)))
	_ = body.Set("retained", obj("generations", float64(retainedGenerations), "vectors", float64(retainedVectors)))
	raw, err := jsjson.Marshal(body)
	return raw, counts, false, err
}

type indexStatement struct {
	ctx context.Context
	*sql.Stmt
}

func (s indexStatement) Query(args ...any) (assertions.Rows, error) {
	return s.QueryContext(s.ctx, args...)
}
