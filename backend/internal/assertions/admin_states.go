package assertions

import (
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

// AdminStates is the ordered, batched equivalent of State. The caller supplies
// decoded record IDs, not storage keys or SQLite's first JSON object member.
// Missing revisions stay zero and repeated IDs retain their original positions.
func (r *Reader) AdminStates(ids []string) (states []State, err error) {
	if len(ids) == 0 {
		return nil, nil
	}
	keys := make([]any, len(ids))
	for i, id := range ids {
		// Match the SQLite text binding used for a single ID, including lone
		// surrogate replacement, before serializing the lookup array.
		keys[i], err = jsjson.UTF8Text(id)
		if err != nil {
			return nil, err
		}
	}
	raw, err := jsjson.Stringify(keys)
	if err != nil {
		return nil, err
	}
	rows, err := r.query(`SELECT wanted.key,s.version,s.deletion_epoch,s.deleted
       FROM json_each(?) AS wanted CROSS JOIN memory_assertion_state AS s
       WHERE s.assertion_id=wanted.value`, raw)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	states = make([]State, len(ids))
	for rows.Next() {
		var i, deleted int
		var state State
		if err = rows.Scan(&i, &state.Version, &state.DeletionEpoch, &deleted); err != nil {
			return nil, err
		}
		state.Deleted = deleted != 0
		states[i] = state
	}
	return states, rows.Err()
}
