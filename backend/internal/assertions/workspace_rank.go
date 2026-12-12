package assertions

import (
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

// WorkspaceRank is snapshot-local ordering metadata, not an assertion or proof.
type WorkspaceRank struct {
	RowID         int64
	ID, LearnedAt string
}

// WorkspaceRanks reads only ordering metadata. Fetching full current records and
// executing source qualification are separate work, inside the same read scope.
func (r *Reader) WorkspaceRanks(input ListRead) (out []WorkspaceRank, err error) {
	if err = r.ready(); err != nil {
		return nil, err
	}
	from, args, err := memoryListFrom(input)
	if err != nil || from == "" {
		return nil, err
	}
	// -> retains JSON string escapes (including isolated UTF-16 surrogates) for
	// the same decoding and collation as the original record path.
	rows, err := r.query(`SELECT memories.rowid,COALESCE(memories.value->'$.id','null'),COALESCE(memories.value->'$.learnedAt','null') FROM `+from, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, rows.Close())
		if err != nil {
			out = nil
		}
	}()
	for rows.Next() {
		var rank WorkspaceRank
		var id, at string
		if err = rows.Scan(&rank.RowID, &id, &at); err != nil {
			return nil, err
		}
		idValue, e := jsjson.Parse(id)
		if e != nil {
			return nil, e
		}
		atValue, e := jsjson.Parse(at)
		if e != nil {
			return nil, e
		}
		rank.ID, _ = idValue.(string)
		rank.LearnedAt, _ = atValue.(string)
		out = append(out, rank)
	}
	return out, rows.Err()
}

// WorkspaceRankedRecord is scoped to the same input predicates as discovery.
// RowID is not persistent identity and never crosses the read/publication scope.
func (r *Reader) WorkspaceRankedRecord(input ListRead, rowID int64) (*Object, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	from, args, err := memoryListFrom(input)
	if err != nil || from == "" {
		return nil, err
	}
	var raw string
	// Rebind and re-run the same SQL predicates (including SQLite's current
	// clock) on every lookup. Only compilation is shared within the page.
	found, err := r.preparedOne("SELECT memories.value FROM "+from+" AND memories.rowid=?", append(args, rowID), &raw)
	if err != nil || !found {
		return nil, err
	}
	value, err := jsjson.Parse(raw)
	if err != nil {
		return nil, err
	}
	record, ok := value.(*Object)
	if !ok {
		return nil, errors.New("assertion_record_object_required")
	}
	return record, nil
}
