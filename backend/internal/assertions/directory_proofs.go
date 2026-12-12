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
	return r.rawProofBodies(ids)
}

// SupportProofBodies is available only to the synchronous support analysis
// reader. It returns no verdict, and its caller must retry ordinary reads on
// overflow or error so the original first-error order is preserved.
func (r *Reader) SupportProofBodies(ids []string) (map[string]string, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if r.supportReads == nil || len(ids) == 0 || len(ids) > 96 {
		return nil, nil
	}
	return r.rawProofBodies(ids)
}

func (r *Reader) rawProofBodies(ids []string) (bodies map[string]string, err error) {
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
	return r.rawRecallPairs(pairs)
}

// SupportRecalls consumes precisely one actual Recalled check, for pairs[0].
// Further hits must invoke AssertReady on their own, just like Recalled.
// If speculative SQL fails, read only the requested pair here (already ready).
func (r *Reader) SupportRecalls(pairs []sourceevents.SnapshotPair) (map[sourceevents.SnapshotPair]bool, error) {
	if e := r.ready(); e != nil {
		return nil, e
	}
	if r.supportReads == nil || len(pairs) == 0 || len(pairs) > 192 {
		return nil, errors.New("support_recall_batch_scope")
	}
	if v, e := r.rawRecallPairs(pairs); e == nil {
		return v, nil
	}
	first := pairs[0]
	var one int
	hit, e := r.one("SELECT 1 FROM recall_tombstones WHERE scene_id=? AND message_id=?", []any{first.SceneID, first.MessageID}, &one)
	if e != nil {
		return nil, e
	}
	return map[sourceevents.SnapshotPair]bool{first: hit}, nil
}

func (r *Reader) rawRecallPairs(pairs []sourceevents.SnapshotPair) (_ map[sourceevents.SnapshotPair]bool, err error) {
	args := make([]any, 0, 2*len(pairs))
	out := make(map[sourceevents.SnapshotPair]bool, len(pairs))
	for _, p := range pairs {
		args = append(args, p.SceneID, p.MessageID)
		out[p] = false
	}
	rows, err := r.query("WITH wanted(scene,id) AS (VALUES (?,?)"+strings.Repeat(",(?,?)", len(pairs)-1)+
		") SELECT scene,id FROM wanted WHERE EXISTS(SELECT 1 FROM recall_tombstones AS t WHERE t.scene_id=wanted.scene AND t.message_id=wanted.id)", args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var p sourceevents.SnapshotPair
		if err := rows.Scan(&p.SceneID, &p.MessageID); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}
