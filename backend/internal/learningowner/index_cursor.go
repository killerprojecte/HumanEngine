package learningowner

import (
	"context"
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// Match the exact input and every field used by indexBatchGuard. Moving
// otherwise identical text to another scope requires a fresh ticket.
func (row indexPendingRow) sameRequest(other indexPendingRow) bool {
	if row.id != other.id || row.content != other.content || str(row.record, "kind") != str(other.record, "kind") {
		return false
	}
	a, b := indexObject(get(row.record, "scope")), indexObject(get(other.record, "scope"))
	return str(a, "kind") == str(b, "kind") && str(a, "sceneId") == str(b, "sceneId") && str(a, "personId") == str(b, "personId")
}

// A checkpoint is evidence only when the corresponding vector still exists
// in this job's space. Checkpoints survive a pause/restart; the cursor does not.
const checkpointJoins = ` LEFT JOIN embedding_rebuild_items c ON c.job_id=? AND c.memory_id=m.id
    LEFT JOIN memory_vectors v ON v.memory_id=m.id AND v.space_id=?`

// The SQL text projection repairs lone UTF-16 surrogates. Read the JSON
// string directly for checkpoint comparisons so that the hash is exactly the
// one used by checkpointIndexRebuild, even when a projected string differs.
const checkpointColumns = `CASE WHEN v.memory_id IS NOT NULL AND c.content_hash IS NOT NULL
    THEN coalesce(m.value -> '$.content','null') ELSE '' END,
    CASE WHEN v.memory_id IS NOT NULL THEN c.content_hash END`

func checkpointMatches(id, raw string, hash *string) (bool, error) {
	if hash == nil {
		return false, nil
	}
	parsed, err := jsjson.Parse(raw)
	if err != nil {
		return false, err
	}
	content, _ := parsed.(string)
	expected, err := indexHash([]any{id, content})
	return expected == *hash, err
}

func (o *Owner) pendingIndexPage(ctx context.Context, ws *recovery.WriteSession, job *Object, before *int64, limit int, check []indexPendingRow) ([]indexPendingRow, *int64, error) {
	args := []any{str(job, "id"), str(job, "spaceId")}
	query := "SELECT m.rowid,m.id," + checkpointColumns
	if check != nil {
		ids := make([]any, len(check))
		for i, row := range check {
			ids[i] = row.id
		}
		raw, err := jsjson.Stringify(ids)
		if err != nil {
			return nil, nil, err
		}
		query += ",1 FROM json_each(?) AS wanted CROSS JOIN memories m ON m.id=wanted.value" + checkpointJoins + " ORDER BY wanted.key"
		args = append([]any{raw}, args...)
	} else {
		// This row-local filter only skips definite non-candidates. Every
		// selected record still traverses its live proofs below. Keeping the
		// predicate in SELECT preserves the bounded rowid seek even for
		// very long stretches of inactive, internal or quarantined rows.
		query += "," + recovery.IndexableAfterRefresh + " FROM memories m" + checkpointJoins
		if before != nil {
			query += " WHERE m.rowid<?"
			args = append(args, *before)
		}
		query += " ORDER BY m.rowid DESC LIMIT ?"
		// Read through an already checkpointed prefix in bounded windows
		// without reopening the writer once per provider-sized batch.
		args = append(args, max(limit, 256))
	}
	rows, err := ws.Query(query, args...)
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	var next *int64
	var last int64
	for rows.Next() {
		var id, raw string
		var hash *string
		var candidate bool
		if err = rows.Scan(&last, &id, &raw, &hash, &candidate); err != nil {
			break
		}
		next = &last
		if !candidate {
			continue
		}
		match, e := checkpointMatches(id, raw, hash)
		if e != nil {
			err = e
			break
		}
		if match {
			continue
		}
		ids = append(ids, id)
		if len(ids) == limit {
			break
		}
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil || len(ids) == 0 {
		return nil, next, err
	}
	records, err := o.d.Memory.RebuildBatchInSession(ctx, ws, ids)
	if err != nil {
		return nil, nil, err
	}
	var pending []indexPendingRow
	for _, record := range records {
		id, content := str(record, "id"), str(record, "content")
		pending = append(pending, indexPendingRow{record, id, content})
	}
	return pending, next, nil
}

// Streaming, same-transaction coverage fences. After a full lifecycle refresh
// every remaining active/disputed verified assertion has live proof.
func (o *Owner) rebuildCoverage(ctx context.Context, ws *recovery.WriteSession, job *Object) (total, done int, err error) {
	if err = o.d.Memory.RefreshIndexSupportInSession(ctx, ws); err != nil {
		return
	}
	const eligible = " WHERE " + recovery.IndexableAfterRefresh
	if str(job, "spaceId") == "" {
		rows, e := ws.Query("SELECT count(*) FROM memories m" + eligible)
		if e != nil {
			return 0, 0, e
		}
		if rows.Next() {
			e = rows.Scan(&total)
		}
		return total, 0, errors.Join(e, rows.Err(), rows.Close())
	}
	rows, err := ws.Query("SELECT m.id,"+checkpointColumns+" FROM memories m"+checkpointJoins+eligible, str(job, "id"), str(job, "spaceId"))
	if err != nil {
		return
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var id, raw string
		var hash *string
		if err = rows.Scan(&id, &raw, &hash); err != nil {
			return
		}
		total++
		match, e := checkpointMatches(id, raw, hash)
		if e != nil {
			return 0, 0, e
		}
		if match {
			done++
		}
	}
	return total, done, rows.Err()
}
