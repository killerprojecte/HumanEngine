package assertions

import "github.com/killerprojecte/HumanEngine/backend/internal/recovery"

// HasNonCanonicalWorkspaceRanks probes the complementary partial index. Rows
// that need locale-aware ordering stay on the general path.
func (r *Reader) HasNonCanonicalWorkspaceRanks(input ListRead) (bool, error) {
	if err := r.ready(); err != nil {
		return false, err
	}
	from, args, err := memoryListFrom(input)
	if err != nil || from == "" {
		return false, err
	}
	var one int
	return r.one("SELECT 1 FROM "+from+" AND ("+recovery.WorkspaceCanonicalRankSQL+")=0 LIMIT 1", args, &one)
}

func (r *Reader) CanonicalWorkspaceRanks(input ListRead, after *WorkspaceRank, batch int) (out []WorkspaceRank, err error) {
	if err = r.ready(); err != nil {
		return nil, err
	}
	from, args, err := memoryListFrom(input)
	if err != nil || from == "" {
		return nil, err
	}
	const learned = "json_extract(memories.value,'$.learnedAt')"
	from += " AND (" + recovery.WorkspaceCanonicalRankSQL + ")=1"
	if after != nil {
		// Indexed upper bound plus the exact offset within a tied timestamp.
		from += " AND " + learned + "<=? AND (" + learned + "<? OR memories.id>?)"
		args = append(args, after.LearnedAt, after.LearnedAt, after.ID)
	}
	rows, err := r.query("SELECT memories.rowid,memories.id,"+learned+" FROM "+from+" ORDER BY "+learned+" DESC,memories.id ASC LIMIT ?", append(args, batch)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item WorkspaceRank
		if err = rows.Scan(&item.RowID, &item.ID, &item.LearnedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
