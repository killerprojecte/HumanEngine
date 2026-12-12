package assertions

import "github.com/killerprojecte/HumanEngine/backend/internal/recovery"

// UnconditionalProfileCount can count without proof traversal only if that
// person's entire selected population consists of source-free manual roots.
// A single other candidate sends this request down the exact authority path.
func (r *Reader) UnconditionalProfileCount(input ListRead) (total int, ok bool, err error) {
	if err = r.ready(); err != nil {
		return
	}
	from, args, err := r.clock.memoryListFrom(input)
	if err != nil || from == "" {
		return 0, false, err
	}
	const predicate = "(" + recovery.DirectoryProofFreeSQL + ")"
	var one int
	other, err := r.one("SELECT 1 FROM "+from+" AND "+predicate+"=0 LIMIT 1", args, &one)
	if err != nil || other {
		return 0, false, err
	}
	other, err = r.one("SELECT 1 FROM memories INDEXED BY memories_profile_compat WHERE "+predicate+
		"=1 AND ("+recovery.ProfileShapeSQL+")=0 AND scope_key=? AND person_id=? LIMIT 1",
		[]any{"scene:" + input.SceneID, input.PersonID}, &one)
	if err != nil || other {
		return 0, false, err
	}
	_, err = r.one("SELECT COUNT(*) FROM memories WHERE "+predicate+"=1 AND scope_key=? AND person_id=? AND json_extract(value,'$.scope.sceneId')=? AND json_extract(value,'$.scope.personId')=?",
		[]any{"scene:" + input.SceneID, input.PersonID, input.SceneID, input.PersonID}, &total)
	return total, err == nil, err
}

// ProfileSliceIDs is used only after UnconditionalProfileCount in the same
// scope; the actual page still loads current records/evidence by those IDs.
func (r *Reader) ProfileSliceIDs(input ListRead, offset, limit int) (out []string, err error) {
	if err = r.ready(); err != nil {
		return
	}
	rows, err := r.query("SELECT id FROM memories WHERE ("+recovery.DirectoryProofFreeSQL+")=1 AND scope_key=? AND person_id=? AND json_extract(value,'$.scope.sceneId')=? AND json_extract(value,'$.scope.personId')=? ORDER BY rowid DESC LIMIT ? OFFSET ?",
		"scene:"+input.SceneID, input.PersonID, input.SceneID, input.PersonID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out = []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
