// Package recovery owns durable authority verification independently from bot scheduling.
package recovery

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/storage"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
)

const ReaderCapability = 11

var authorityInstancePattern = regexp.MustCompile(`^[a-f0-9-]{36}$`)

type Head struct {
	InstanceID string `json:"instanceId"`
	Sequence   int64  `json:"sequence"`
	Hash       string `json:"hash"`
}
type Gate struct {
	Head          Head   `json:"head"`
	Authority     string `json:"authority"`
	MinimumReader int64  `json:"minimumReader"`
	State         string `json:"state"`
}
type Query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ReadGate(ctx context.Context, q Query) (Gate, error) {
	var raw string
	var g Gate
	if err := q.QueryRowContext(ctx, "SELECT value FROM main.recovery_gate WHERE id=1").Scan(&raw); err != nil {
		return g, err
	}
	g, _, err := decodeGate(raw)
	if err != nil {
		return g, err
	}
	if g.State != "ready" || g.MinimumReader > ReaderCapability {
		return g, errors.New("recovery_gate_invalid")
	}
	return g, nil
}

type stamp struct{ data, schema, changes int64 }

// ErrPublicationHeadChanged is safe to classify in diagnostics. It says
// nothing about whether the update is local or safe to retry.
var ErrPublicationHeadChanged = errors.New("recovery_authority_head_changed")

// authorityHeadAhead marks a verified read rejected before any callback ran.
type authorityHeadAhead struct {
	issuer *Authority
	flight *intentFlight
}

func (*authorityHeadAhead) Error() string { return ErrPublicationHeadChanged.Error() }
func (*authorityHeadAhead) Unwrap() error { return ErrPublicationHeadChanged }

type intentFlight struct {
	expected  atomic.Pointer[Head]
	done      chan struct{}
	committed bool // published by closing done
}

// Each full audit starts a new local append run. This is only a hint to
// discard and recompute a pure projection, never a substitute for an audit.
type appendRun struct {
	audit uint64
	head  Head
}

type Authority struct {
	mu     authorityLock
	pool   *sql.DB
	conn   *sql.Conn
	path   string
	cached bool
	writer bool
	head   Head
	stamp  stamp
	scans  uint64
	intent atomic.Pointer[intentFlight]
	origin *Authority
	local  atomic.Pointer[appendRun]
}

func Open(ctx context.Context, path string) (*Authority, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return nil, errors.New("recovery_authority_missing")
	}
	info, err := os.Lstat(filepath.Join(path, "authority.sqlite"))
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("recovery_authority_invalid")
	}
	pool, err := storage.OpenExisting(filepath.Join(path, "authority.sqlite"), true)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		pool.Close()
		return nil, err
	}
	a := &Authority{pool: pool, conn: conn, path: path}
	var mode string
	if err = conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
		a.Close()
		return nil, errors.New("recovery_read_journal_unsupported")
	}
	return a, nil
}
func (a *Authority) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return errors.Join(a.conn.Close(), a.pool.Close())
}
func (a *Authority) Scans() uint64 { a.mu.Lock(); defer a.mu.Unlock(); return a.scans }

// Publish reserves authority before main's WAL snapshot and retains it through
// output enqueueing. emit must accept owned output synchronously, never drain a
// socket or wait for another worker. A successful emit is irrevocable even if
// later rollback fails; the returned error must not be used to replay output.
// It never calls a bot owner or waits for a main acknowledgement.
func (a *Authority) Publish(ctx context.Context, main *sql.DB, read func(*sql.Conn) ([]byte, error), emit func([]byte) error) error {
	return a.publish(ctx, main, func(conn *sql.Conn, _ Gate) ([]byte, error) {
		return read(conn)
	}, emit)
}
func (a *Authority) publish(ctx context.Context, main *sql.DB, read func(*sql.Conn, Gate) ([]byte, error), emit func([]byte) error) (err error) {
	// A pool checkout is not a SQLite snapshot. Do it before authority so a
	// bounded shared pool cannot form a main-connection/authority-mutex cycle.
	conn, err := main.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = a.mu.LockContext(ctx); err != nil {
		return err
	}
	defer a.mu.Unlock()
	return a.publishLocked(ctx, conn, read, emit)
}

// withPublication reserves and audits the sidecar while the caller owns a.mu.
// The reservation can cover either the initial WAL pin or the final enqueue.
func (a *Authority) withPublication(ctx context.Context, fn func(Head) error) (err error) {
	if err = beginOwned(ctx, a.conn, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		e := rollbackOwned(a.conn)
		if e != nil {
			a.cached = false
		}
		err = errors.Join(err, e)
	}()
	head, err := a.current(ctx)
	if err != nil {
		return err
	}
	// The full audit establishes an ordinary identity table before a write is attempted.
	// mode=rw rejects native readonly fallback; the zero-row write proves capability.
	if _, err = a.conn.ExecContext(ctx, "UPDATE main.identity SET id=id WHERE 0"); err != nil {
		return err
	}
	return fn(head)
}

func (a *Authority) snapshotGate(ctx context.Context, conn *sql.Conn, head Head) (Gate, error) {
	gate, err := ReadGate(ctx, conn)
	if err != nil {
		return Gate{}, err
	}
	var mainMode, authorityMode string
	if err = conn.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&mainMode); err != nil {
		return Gate{}, err
	}
	if err = a.conn.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&authorityMode); err != nil {
		return Gate{}, err
	}
	if mainMode != "wal" || authorityMode != "delete" {
		return Gate{}, errors.New("recovery_read_journal_unsupported")
	}
	if gate.Authority != a.path || gate.Head != head {
		if gate.Authority == a.path && gate.Head.InstanceID == head.InstanceID && gate.Head.Sequence < head.Sequence {
			// Bind a gap to the exact writer and flight while this
			// reservation still excludes the next sidecar append.
			gap := &authorityHeadAhead{}
			if owner := a.origin; owner != nil {
				if flight := owner.intent.Load(); flight != nil {
					if expected := flight.expected.Load(); expected != nil && *expected == head {
						gap.issuer, gap.flight = a, flight
					}
				}
			}
			return Gate{}, gap
		}
		return Gate{}, ErrPublicationHeadChanged
	}
	return gate, nil
}

func (a *Authority) publishLocked(ctx context.Context, conn *sql.Conn, read func(*sql.Conn, Gate) ([]byte, error), emit func([]byte) error) error {
	return a.withPublication(ctx, func(head Head) (err error) {
		if err = beginOwned(ctx, conn, "BEGIN"); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, rollbackOwned(conn)) }()
		gate, err := a.snapshotGate(ctx, conn, head)
		if err != nil {
			return err
		}
		bytes, err := read(conn, gate)
		if err != nil {
			return err
		}
		return a.enqueueLocked(ctx, conn, head, gate, bytes, emit)
	})
}

// enqueueLocked is the sole final check for a publication. Both transactions
// must still be owned, with this gate from snapshotGate under this reservation.
func (a *Authority) enqueueLocked(ctx context.Context, conn *sql.Conn, head Head, gate Gate, bytes []byte, emit func([]byte) error) error {
	// The authority reservation still excludes every writer. The main view is
	// the WAL snapshot used for the projection or its exact revalidation
	// (a later WAL commit is allowed). Final validation mirrors the TS
	// host's observed-head/gate check immediately before its output enqueue.
	for _, owned := range []*sql.Conn{a.conn, conn} {
		active, stateErr := transactionActive(owned)
		if stateErr != nil {
			return stateErr
		}
		if !active {
			return errors.New("recovery_publication_snapshot_lost")
		}
	}
	finalGate, err := ReadGate(ctx, conn)
	if err != nil {
		return err
	}
	if finalGate != gate || finalGate.Head != head {
		return ErrPublicationHeadChanged
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return emit(bytes)
}
func (a *Authority) current(ctx context.Context) (Head, error) {
	var identity string
	if err := a.conn.QueryRowContext(ctx, "SELECT id FROM main.identity LIMIT 1").Scan(&identity); err != nil {
		return Head{}, err
	}
	s, err := a.readStamp(ctx)
	if err != nil {
		return Head{}, err
	}
	if a.cached && a.stamp == s {
		return a.head, nil
	}
	var verified Head
	if a.cached {
		verified = a.head
	}
	a.cached = false
	head, err := a.scanChain(ctx, verified)
	if err != nil {
		return Head{}, err
	}
	a.head = head
	a.stamp = s
	a.cached = true
	if a.writer {
		a.local.Store(&appendRun{a.scans, head})
	}
	return head, nil
}
func (a *Authority) readStamp(ctx context.Context) (stamp, error) {
	var s stamp
	for query, dst := range map[string]*int64{"PRAGMA main.data_version": &s.data, "PRAGMA main.schema_version": &s.schema, "SELECT total_changes()": &s.changes} {
		if err := a.conn.QueryRowContext(ctx, query).Scan(dst); err != nil {
			return s, err
		}
	}
	return s, nil
}
func (a *Authority) scan(ctx context.Context) (Head, error) {
	return a.scanChain(ctx, Head{})
}

func (a *Authority) scanChain(ctx context.Context, verified Head) (Head, error) {
	a.scans++
	expected := map[string]string{"identity": "createtableidentity(idtextprimarykey,formatintegernotnull)", "revocations": "createtablerevocations(sequenceintegerprimarykey,previous_hashtextnotnull,payloadtextnotnull,hashtextnotnull)"}
	rows, err := a.conn.QueryContext(ctx, "SELECT name,type,sql FROM main.sqlite_master WHERE name IN ('identity','revocations')")
	if err != nil {
		return Head{}, err
	}
	count := 0
	for rows.Next() {
		var name, kind, ddl string
		if err = rows.Scan(&name, &kind, &ddl); err != nil {
			rows.Close()
			return Head{}, err
		}
		normalized := strings.ToLower(strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, ddl))
		if kind != "table" || normalized != expected[name] {
			rows.Close()
			return Head{}, errors.New("recovery_schema_unsupported")
		}
		count++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Head{}, err
	}
	if count != 2 {
		return Head{}, errors.New("recovery_schema_unsupported")
	}
	var h Head
	var format, countIdentity int
	if err = a.conn.QueryRowContext(ctx, "SELECT id,format,(SELECT count(*) FROM main.identity) FROM main.identity").Scan(&h.InstanceID, &format, &countIdentity); err != nil {
		return h, err
	}
	if countIdentity != 1 || format != 1 {
		return h, errors.New("recovery_format_unsupported")
	}
	// The existing transaction pins the entire ledger. A matching digest
	// at an already audited sequence can save JSON parsing only: every row,
	// payload byte and predecessor still participates in the SHA-256 walk
	// below. No cached prefix survives a different identity, fork or rewind.
	var through int64
	if verified.Sequence > 0 && verified.InstanceID == h.InstanceID {
		var match bool
		if err = a.conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM main.revocations WHERE sequence=? AND hash=?)", verified.Sequence, verified.Hash).Scan(&match); err != nil {
			return h, err
		}
		if match {
			through = verified.Sequence
		}
	}
	h.Hash = strings.Repeat("0", 64)
	rows, err = a.conn.QueryContext(ctx, "SELECT sequence,previous_hash,payload,hash FROM main.revocations ORDER BY sequence")
	if err != nil {
		return h, err
	}
	defer rows.Close()
	prefix := append([]byte(h.InstanceID), '|')
	var encoded [2 * sha256.Size]byte
	for rows.Next() {
		var seq int64
		var previous, payload, digest string
		if err = rows.Scan(&seq, &previous, &payload, &digest); err != nil {
			return h, err
		}
		raw := strconv.AppendInt(prefix, seq, 10)
		raw = append(raw, '|')
		raw = append(raw, previous...)
		raw = append(raw, '|')
		raw = append(raw, payload...)
		sum := sha256.Sum256(raw)
		prefix = raw[:len(prefix)]
		hex.Encode(encoded[:], sum[:])
		if seq != h.Sequence+1 || previous != h.Hash || string(encoded[:]) != digest {
			return h, errors.New("recovery_chain_invalid")
		}
		if seq > through {
			if err = ValidateEvent(payload); err != nil {
				return h, err
			}
		}
		h.Sequence = seq
		h.Hash = digest
	}
	return h, rows.Err()
}
