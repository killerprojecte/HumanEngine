package assertions

import (
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// WorkspaceRank is snapshot-local ordering metadata, not an assertion or proof.
type WorkspaceRank struct {
	RowID         int64
	ID, LearnedAt string
}

// WorkspaceRanks reads only ordering metadata. Fetching full current records and
// executing source qualification are separate work, inside the same read scope.
func (r *Reader) WorkspaceRanks(input ListRead) ([]WorkspaceRank, error) {
	return r.workspaceRanks(input, "")
}

// WorkspaceRankPlan is for the canonical locale only. The returned ranks
// always use ICU; seek=true adds the complementary indexed stream. Only a
// native pinned read without an injected readiness policy may split a query.
func (r *Reader) WorkspaceRankPlan(input ListRead) (ranks []WorkspaceRank, seek bool, err error) {
	// An explicit ID filter joins json_each (which has its own value
	// column). Keep the qualified general query, not a scene index
	// predicate that would be ambiguous on that join.
	if input.IDs != nil {
		ranks, err = r.WorkspaceRanks(input)
		return ranks, false, err
	}
	legacy, err := r.HasNonCanonicalWorkspaceRanks(input)
	if err != nil {
		return nil, false, err
	}
	if r.splitRanks && r.clock == nil && !input.Simulation && input.SceneOnly {
		if input.PersonID != "" {
			// A rare person would force a walk of the entire ordered scene
			// just to discover the end. Probe (scope,person) instead. An
			// exact batch is NOT a complete result; discard it and seek.
			few, e := r.workspaceRanks(input, " LIMIT 32")
			if e != nil || len(few) < 32 {
				return few, false, e
			}
		}
		if legacy {
			// The general path observes SQL eligibility in one statement.
			// Keep that behavior whenever a hidden or visible row might
			// cross a clock boundary. Unknown/noncanonical dates count too.
			// Existing SQLite GLOB and length(TEXT) predicates stop at a
			// NUL. Check the *index keys* including any suffix, without
			// decoding records or changing the persisted index definition.
			const unsafe = `SELECT 1 FROM memories WHERE scope_key=?1 AND (` + recovery.PeopleFromSQL + `) IS NOT NULL
      UNION ALL SELECT 1 FROM memories WHERE scope_key=?1 AND (` + recovery.PeopleUntilSQL + `) IS NOT NULL
      UNION ALL SELECT 1 FROM memories WHERE scope_key=?1 AND (` + recovery.WorkspaceCanonicalRankSQL + `)=1
        AND (octet_length(id)<>36 OR octet_length(json_extract(value,'$.learnedAt'))<>24)
      LIMIT 1`
			key := "scene:" + input.SceneID
			var one int
			found, e := r.one(unsafe, []any{key}, &one)
			if e != nil {
				return nil, false, e
			}
			if !found {
				ranks, e := r.workspaceRanks(input, " AND ("+recovery.WorkspaceCanonicalRankSQL+")=0")
				return ranks, true, e
			}
		}
	}
	if !legacy {
		return nil, true, nil
	}
	ranks, err = r.WorkspaceRanks(input)
	return ranks, false, err
}

func (r *Reader) workspaceRanks(input ListRead, suffix string) (out []WorkspaceRank, err error) {
	if err = r.ready(); err != nil {
		return nil, err
	}
	from, args, err := memoryListFrom(input)
	if err != nil || from == "" {
		return nil, err
	}
	from += suffix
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
