package recovery

import (
	"context"
	"errors"
	"strings"
)

// InitializeOfflineMemory preserves the source constructor's independent base,
// lineage, relation, commitment, projection and history schema phases.
func (m *Maintenance) InitializeOfflineMemory(ctx context.Context) error {
	for _, statement := range strings.Split(memoryStorageDDL, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if e := m.Apply(ctx, 1, func(tx *MaintenanceTx) error { _, e := tx.ExecContext(ctx, statement); return e }); e != nil {
			return e
		}
	}
	if e := m.Apply(ctx, 1, func(tx *MaintenanceTx) error {
		if _, e := tx.ExecContext(ctx, memorySupportsDDL); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, `UPDATE memories SET value=json_set(value,'$.lineageStatus','unverified') WHERE json_extract(value,'$.origin')='learned' AND json_extract(value,'$.lineageStatus') IS NULL`)
		return e
	}); e != nil {
		return e
	}
	if e := m.Apply(ctx, 1, func(tx *MaintenanceTx) error { return tx.EnsureRelationStorageSchema(ctx) }); e != nil {
		return e
	}
	if e := m.Apply(ctx, 1, func(tx *MaintenanceTx) error { return tx.EnsureCommitmentStorageSchema(ctx) }); e != nil {
		return e
	}
	if e := m.Apply(ctx, 1, func(tx *MaintenanceTx) error { _, e := tx.ExecContext(ctx, projectionOutboxDDL); return e }); e != nil {
		return e
	}
	if e := m.Apply(ctx, 1, func(tx *MaintenanceTx) error {
		var enabled bool
		if e := tx.QueryRowContext(ctx, "SELECT sqlite_compileoption_used('ENABLE_FTS5')").Scan(&enabled); e != nil {
			return e
		}
		if !enabled {
			return errors.New("projection_fts5_required: build backend with -tags sqlite_fts5")
		}
		if _, e := tx.ExecContext(ctx, projectionProcessorDDL); e != nil {
			return e
		}
		for _, statement := range []string{ClearProjectionLocatorSQL, PopulateProjectionLocatorSQL} {
			if _, e := tx.ExecContext(ctx, statement); e != nil {
				return e
			}
		}
		// Refuse a partial staging rebuild (including an ignored insert).
		// No work may consume this locator until the same transaction verifies
		// that each virtual row is covered, with no extra pairs.
		var complete bool
		if e := tx.QueryRowContext(ctx, `SELECT COUNT(*)=COUNT(l.fts_rowid)
            AND COUNT(*)=(SELECT COUNT(*) FROM main.memory_fts_row_locator)
            FROM main.memory_fts AS f LEFT JOIN main.memory_fts_row_locator AS l
            ON l.assertion_id=f.assertion_id AND l.fts_rowid=f.rowid
            WHERE f.assertion_id IS NOT NULL`).Scan(&complete); e != nil {
			return e
		}
		if !complete {
			return errors.New("projection_locator_incomplete")
		}
		return nil
	}); e != nil {
		return e
	}
	return m.Apply(ctx, 1, func(tx *MaintenanceTx) error {
		var exists bool
		if e := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='memory_assertion_revision_parents')").Scan(&exists); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, assertionHistoryDDL); e != nil {
			return e
		}
		if !exists {
			_, e := tx.ExecContext(ctx, assertionParentBackfill)
			return e
		}
		return nil
	})
}
