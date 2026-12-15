// Package assertions owns current and historical assertion persistence. Its
// storage reads do not authorize model/API exposure.
package assertions

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sync/atomic"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsdate"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

type Object = jsjson.Object
type Rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}
type Options struct {
	OperationID func() string
	AssertReady func() error
	Now         func() string
	DateParser  *jsdate.Parser
}
type Store struct {
	main         *sql.DB
	authority    *recovery.Authority
	session      *recovery.WriteSession
	maintenance  *maintenanceScope
	bindingError error
	options      Options
}
type Reader struct {
	clock        *PeopleClock
	guardClock   func(func(float64, bool) bool) error
	query        func(string, ...any) (Rows, error)
	ready        func() error
	check        func() error
	prepare      func(string) (preparedRead, error)
	supportReads *supportReadScope
	pinnedRead   bool
	splitRanks   bool
	// Generic borrowed readers can prepare only a restricted SQL catalog.
	// History opt-in is reserved for the native owner and its pure projection.
	prepareHistory bool
	stableSupport  func(func(*Reader) error) (bool, error)
}

func New(main *sql.DB, authority *recovery.Authority, options Options) (*Store, error) {
	if main == nil || authority == nil {
		return nil, errors.New("assertion_authority_required")
	}
	if options.DateParser == nil {
		p, e := jsdate.New("UTC")
		if e != nil {
			return nil, e
		}
		options.DateParser = p
	}
	return &Store{main: main, authority: authority, options: options}, nil
}

// OwnedBy identifies a live root store, never a borrowed writer or maintenance
// capability. Administrative composition must retain this exact owner.
func (s *Store) OwnedBy(main *sql.DB, authority *recovery.Authority) bool {
	return s != nil && main != nil && authority != nil && s.main == main && s.authority == authority && s.session == nil && s.maintenance == nil && s.bindingError == nil
}

// WithSession borrows an existing transaction. It does not start one or alter its
// commit semantics. Methods reject an expired or differently-owned capability.
func (s *Store) WithSession(session *recovery.WriteSession) *Store {
	n := *s
	n.session = session
	if s.maintenance != nil {
		n.bindingError = errors.New("assertion_live_session_required")
		return &n
	}
	if session == nil {
		n.bindingError = errors.New("assertion_transaction_required")
	} else {
		n.bindingError = session.CheckBinding(s.authority, s.main)
	}
	return &n
}
func (s *Store) requireTransaction() error {
	if s.bindingError != nil {
		return s.bindingError
	}
	if s.maintenance != nil {
		return s.maintenance.tx.CheckBinding(s.maintenance.ctx, s.maintenance.owner)
	}
	if s.session == nil {
		return errors.New("assertion_transaction_required")
	}
	return s.session.CheckBinding(s.authority, s.main)
}
func (s *Store) ready() error {
	if e := s.requireTransaction(); e != nil {
		return e
	}
	if s.maintenance != nil {
		return nil
	}
	if s.options.AssertReady != nil {
		if e := s.options.AssertReady(); e != nil {
			return e
		}
	}
	return s.session.AssertReady()
}
func (s *Store) Transaction(ctx context.Context, fn func(*Store) error) error {
	if s.bindingError != nil {
		return s.bindingError
	}
	if s.maintenance != nil {
		return s.maintenance.tx.Apply(ctx, 1, func(child *recovery.MaintenanceTx) error { return fn(s.withMaintenanceChild(ctx, child)) })
	}
	if s.session != nil {
		return s.session.WithSavepoint(func(child *recovery.WriteSession) error { return fn(s.WithSession(child)) })
	}
	return s.authority.WithWriteSession(ctx, s.main, func(child *recovery.WriteSession) error { return fn(s.WithSession(child)) })
}

// Initialize is explicit writer initialization. Constructing a reader never
// creates tables or imports legacy assertions.
func (s *Store) Initialize(ctx context.Context) error {
	if s.maintenance != nil {
		return errors.New("assertion_live_initialization_required")
	}
	return s.Transaction(ctx, func(b *Store) error {
		if e := b.session.EnsureMemoryStorageSchema(); e != nil {
			return e
		}
		return b.session.EnsureAssertionHistorySchema()
	})
}
func (s *Store) reader() *Reader {
	r := &Reader{ready: s.ready, check: s.requireTransaction, prepare: func(q string) (preparedRead, error) {
		if e := s.requireTransaction(); e != nil {
			return nil, e
		}
		if s.maintenance != nil {
			statement, e := s.maintenance.tx.PrepareQuery(s.maintenance.ctx, q)
			if e != nil {
				return nil, e
			}
			return &maintenancePreparedRead{statement}, nil
		}
		statement, e := s.session.PrepareQuery(q)
		if e != nil {
			return nil, e
		}
		return &sessionPreparedRead{statement}, nil
	}, query: func(q string, args ...any) (Rows, error) {
		if e := s.requireTransaction(); e != nil {
			return nil, e
		}
		if s.maintenance != nil {
			return s.maintenance.tx.QueryContext(s.maintenance.ctx, q, bind(args)...)
		}
		return s.session.Query(q, bind(args)...)
	}}
	r.prepareHistory = s.session != nil && s.maintenance == nil
	if r.prepareHistory && s.options.AssertReady == nil {
		r.stableSupport = func(analyze func(*Reader) error) (bool, error) {
			return s.session.WithStableSupportRead(func(scope *recovery.WorkingSetReadSession) error {
				// Keep the ordinary support input adapters. Only the
				// physical read/ready capability has been borrowed.
				reader, err := s.BorrowReader(scope.CheckScope, func(q string, args ...any) (Rows, error) {
					return scope.Query(q, args...)
				}, func(q string) (PreparedRead, error) {
					stmt, err := scope.PrepareQuery(q)
					if err != nil {
						return nil, err
					}
					return preparedProjectionStatement{stmt}, nil
				})
				if err != nil {
					return err
				}
				reader.prepareHistory = true
				return analyze(reader)
			})
		}
	}
	return r
}
func (s *Store) Read(ctx context.Context, fn func(*Reader) error) error {
	if s.bindingError != nil {
		return s.bindingError
	}
	if s.session != nil || s.maintenance != nil {
		return fn(s.reader())
	}
	return s.authority.Publish(ctx, s.main, s.publicationRead(ctx, func(r *Reader) ([]byte, error) {
		return nil, fn(r)
	}), func([]byte) error { return nil })
}

// BindPublishedRead binds the native assertion reader to this installation's
// read publisher. The owner checks lifetime and recovery readiness on each read.
func (s *Store) BindPublishedRead(publisher *recovery.ReadPublisher) (func(context.Context, func(*Reader) ([]byte, error), func([]byte) error) error, error) {
	if !s.OwnedBy(s.main, s.authority) || !publisher.OwnedBy(s.main, s.authority) {
		return nil, errors.New("assertion_published_read_binding")
	}
	return func(ctx context.Context, fn func(*Reader) ([]byte, error), emit func([]byte) error) error {
		return s.authority.PublishSnapshot(ctx, s.main, publisher, s.publicationRead(ctx, fn), emit)
	}, nil
}

// BindPreparedRead is only for read-only projections without side effects.
// Publication may recalculate after a concurrent writer; a callback must not
// retain values through any external channel until emit has accepted them.
func (s *Store) BindPreparedRead(publisher *recovery.ReadPublisher) (func(context.Context, func(*Reader) ([]byte, error), func([]byte) error) error, error) {
	if !s.OwnedBy(s.main, s.authority) || !publisher.OwnedBy(s.main, s.authority) {
		return nil, errors.New("assertion_published_read_binding")
	}
	return func(ctx context.Context, fn func(*Reader) ([]byte, error), emit func([]byte) error) error {
		return publisher.PublishPrepared(ctx, func(scope *recovery.WorkingSetReadSession) ([]byte, error) {
			r, err := s.BorrowPinnedReader(scope)
			if err != nil {
				return nil, err
			}
			r.guardClock = scope.GuardPreparedClock
			return fn(r)
		}, emit)
	}, nil
}

// BorrowPinnedReader binds the existing owner's native read-only snapshot.
// The composition still verifies store/owner identity before borrowing.
func (s *Store) BorrowPinnedReader(scope *recovery.WorkingSetReadSession) (*Reader, error) {
	if scope == nil {
		return nil, errors.New("assertion_read_scope_required")
	}
	r, err := s.BorrowReader(scope.CheckScope, func(q string, args ...any) (Rows, error) {
		return scope.Query(q, args...)
	}, func(q string) (PreparedRead, error) {
		statement, err := scope.PrepareQuery(q)
		return preparedProjectionStatement{statement}, err
	})
	if err == nil {
		r.pinnedRead = true
		r.splitRanks = s.options.AssertReady == nil
	}
	return r, err
}

type preparedProjectionStatement struct {
	*recovery.WorkingSetReadStatement
}

func (s preparedProjectionStatement) Query(args ...any) (Rows, error) {
	return s.WorkingSetReadStatement.Query(args...)
}

func (s *Store) publicationRead(ctx context.Context, fn func(*Reader) ([]byte, error)) func(*sql.Conn) ([]byte, error) {
	return func(conn *sql.Conn) ([]byte, error) {
		var active atomic.Bool
		active.Store(true)
		defer active.Store(false)
		check := func() error {
			if !active.Load() {
				return sql.ErrTxDone
			}
			return ctx.Err()
		}
		alive := func() error {
			if e := check(); e != nil {
				return e
			}
			if s.options.AssertReady != nil {
				return s.options.AssertReady()
			}
			return nil
		}
		r := &Reader{ready: alive, check: check, prepare: func(q string) (preparedRead, error) {
			if e := check(); e != nil {
				return nil, e
			}
			statement, e := conn.PrepareContext(ctx, q)
			if e != nil {
				return nil, e
			}
			return &publicationPreparedRead{statement: statement, ctx: ctx, check: check}, nil
		}, query: func(q string, args ...any) (Rows, error) {
			if e := check(); e != nil {
				return nil, e
			}
			return conn.QueryContext(ctx, q, bind(args)...)
		}}
		return fn(r)
	}
}
func (s *Store) exec(q string, args ...any) error {
	if e := s.requireTransaction(); e != nil {
		return e
	}
	if s.maintenance != nil {
		_, e := s.maintenance.tx.ExecContext(s.maintenance.ctx, q, bind(args)...)
		return e
	}
	_, e := s.session.Exec(q, bind(args)...)
	return e
}
func bind(args []any) []any {
	out := make([]any, len(args))
	for i, v := range args {
		if str, ok := v.(string); ok {
			bound, e := jsjson.UTF8Text(str)
			if e == nil {
				v = bound
			}
		}
		out[i] = v
	}
	return out
}
func (r *Reader) one(q string, args []any, dest ...any) (exists bool, err error) {
	rows, err := r.query(q, args...)
	if err != nil {
		return
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	if rows.Next() {
		return true, rows.Scan(dest...)
	}
	return false, rows.Err()
}
func (s *Store) now() string {
	if s.options.Now != nil {
		return s.options.Now()
	}
	return isoMillis(time.Now().UnixMilli())
}
func obj(pairs ...any) *Object {
	o := new(Object)
	for i := 0; i < len(pairs); i += 2 {
		_ = o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}
func get(v any, k string) any {
	if o, ok := v.(*Object); ok && o != nil {
		x, _ := o.Get(k)
		return x
	}
	return nil
}
func str(v any) string  { s, _ := v.(string); return s }
func array(v any) []any { a, _ := v.([]any); return a }
func scope(record *Object) string {
	v := get(record, "scope")
	if get(v, "kind") == "scene" {
		return "scene:" + str(get(v, "sceneId"))
	}
	return "shared:public"
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0 && !math.IsNaN(x)
	}
	return true
}
