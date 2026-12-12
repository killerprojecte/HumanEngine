package assertions

import (
	"errors"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

// DirectoryProofBodies fetches only raw proof bodies for a bounded batch on the
// current snapshot. Absent rows are not proof, and callers still run authority.
func (r *Reader) DirectoryProofBodies(ids []string) (bodies map[string]string, err error) {
	if err = r.check(); err != nil {
		return nil, err
	}
	if !r.pinnedRead || len(ids) == 0 || len(ids) > 96 {
		return nil, errors.New("directory_proof_batch_scope")
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.query("SELECT memory_id,value FROM memory_supports WHERE memory_id IN (?"+strings.Repeat(",?", len(args)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, rows.Close())
	}()
	bodies = make(map[string]string, len(ids))
	left := 2 << 20 // Skip prefetch on unusually large proof bodies.
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		left -= len(raw)
		if left < 0 {
			return nil, errors.New("directory_proof_batch_bytes")
		}
		bodies[id] = raw
	}
	return bodies, rows.Err()
}

// DirectoryRecallSnapshot reads exactly the same tombstone existence as
// Recalled, for explicit pairs only and in the same pinned read transaction.
func (r *Reader) DirectoryRecallSnapshot(pairs []sourceevents.SnapshotPair) (_ map[sourceevents.SnapshotPair]bool, err error) {
	if err = r.ready(); err != nil {
		return nil, err
	}
	if !r.pinnedRead || len(pairs) == 0 || len(pairs) > 192 {
		return nil, nil
	}
	args := make([]any, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.SceneID, p.MessageID)
	}
	rows, err := r.query("WITH wanted(scene,id) AS (VALUES (?,?)"+strings.Repeat(",(?,?)", len(pairs)-1)+
		") SELECT scene,id,EXISTS(SELECT 1 FROM recall_tombstones AS t WHERE t.scene_id=wanted.scene AND t.message_id=wanted.id) FROM wanted", args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	out := make(map[sourceevents.SnapshotPair]bool, len(pairs))
	for rows.Next() {
		var p sourceevents.SnapshotPair
		var recalled bool
		if err := rows.Scan(&p.SceneID, &p.MessageID, &recalled); err != nil {
			return nil, err
		}
		out[p] = recalled
	}
	return out, rows.Err()
}
