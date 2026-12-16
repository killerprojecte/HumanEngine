package recovery

import (
	"context"
	"database/sql"
	"errors"
)

// Only SQL plans and one exact, immutable gate decode are reused during
// repeated ReadyHead calls. No readiness outcome is retained. Each check
// reads the main gate and pins a new sidecar transaction under Authority.mu.
// The child owns its handles; they never cross a scope or connection change.
type readyStatements struct {
	count                        int
	raw                          string
	decoded                      Gate
	main, identity, data, schema *sql.Stmt
}

func (p *readyStatements) close() (err error) {
	for _, stmt := range [...]*sql.Stmt{p.main, p.identity, p.data, p.schema} {
		if stmt != nil {
			err = errors.Join(err, stmt.Close())
		}
	}
	*p = readyStatements{}
	return
}

func readyLookup(ctx context.Context, conn *sql.Conn, stmt **sql.Stmt, query string, dest ...any) error {
	if *stmt == nil {
		prepared, e := conn.PrepareContext(ctx, query)
		if e != nil {
			return e
		}
		*stmt = prepared
	}
	return (*stmt).QueryRowContext(ctx).Scan(dest...)
}

func (p *readyStatements) gate(s *WriteSession) (Gate, error) {
	if p.count < 4 {
		p.count++
		g, _, e := s.gate()
		return g, e
	}
	var raw string
	if e := readyLookup(s.ctx, s.conn, &p.main, "SELECT value FROM main.recovery_gate WHERE id=1", &raw); e != nil {
		return Gate{}, e
	}
	if p.raw == "" || raw != p.raw {
		g, _, e := decodeGate(raw)
		if e != nil {
			return Gate{}, e
		}
		p.raw, p.decoded = raw, g
	}
	if p.decoded.Authority != s.authority.path {
		return Gate{}, errors.New("recovery_authority_not_bound")
	}
	return p.decoded, nil
}

// As in current, touch main.identity before either PRAGMA so both cookies
// belong to one pinned sidecar image. The total_changes check also detects
// writes performed on the very same connection. Never infer a grant from a
// digest, a timer, the main transaction or a single data_version match.
func (p *readyStatements) head(ctx context.Context, a *Authority) (Head, error) {
	if p.main == nil || !a.cached {
		return a.current(ctx)
	}
	var identity string
	var now stamp
	if e := readyLookup(ctx, a.conn, &p.identity, "SELECT id,total_changes() FROM main.identity LIMIT 1", &identity, &now.changes); e != nil {
		return Head{}, e
	}
	if e := readyLookup(ctx, a.conn, &p.data, "PRAGMA main.data_version", &now.data); e != nil {
		return Head{}, e
	}
	if e := readyLookup(ctx, a.conn, &p.schema, "PRAGMA main.schema_version", &now.schema); e != nil {
		return Head{}, e
	}
	if now != a.stamp {
		return a.current(ctx)
	}
	return a.head, nil
}
