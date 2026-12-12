package assertions

import (
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

// ListRead is fixed readMemoryList scope data. Nil IDs means omitted; a nonnil
// empty slice deliberately selects nothing. This is not an exposure capability.
type ListRead struct {
	SceneID    string
	Simulation bool
	PersonID   string
	IDs        []string
	SceneOnly  bool
	Kind       string
}

const visibilityStart = " AND json_extract(memories.value,'$.internalUse') IS NULL AND COALESCE(json_extract(memories.value,'$.lineageStatus'),'') != 'quarantined' AND json_extract(memories.value,'$.status') IN ('active','disputed') AND (json_extract(memories.value,'$.validFrom') IS NULL OR julianday(json_extract(memories.value,'$.validFrom')) <= "
const visibilityEnd = ") AND (json_extract(memories.value,'$.validUntil') IS NULL OR julianday(json_extract(memories.value,'$.validUntil')) > "

func memoryListFrom(input ListRead) (string, []any, error) {
	return (*PeopleClock)(nil).memoryListFrom(input)
}

func (clock *PeopleClock) memoryListFrom(input ListRead) (string, []any, error) {
	scope := "(scope_key=? OR scope_key='shared:public')"
	args := []any{"scene:" + input.SceneID}
	if input.Simulation {
		if input.PersonID != "" {
			return "", nil, nil
		}
		scope = "scope_key='shared:public'"
		args = nil
	} else if input.PersonID != "" {
		scope = "scope_key=? AND person_id=?"
		args = append(args, input.PersonID)
	} else if input.SceneOnly {
		scope = "scope_key=?"
	}
	if input.Kind != "" {
		scope += " AND json_extract(memories.value,'$.kind')=?"
		args = append(args, input.Kind)
	}
	from := "memories"
	prefix := ""
	if input.IDs != nil {
		unique := []any{}
		seen := map[string]bool{}
		for _, id := range input.IDs {
			if !seen[id] {
				seen[id] = true
				unique = append(unique, id)
			}
		}
		raw, e := jsjson.Stringify(unique)
		if e != nil {
			return "", nil, e
		}
		from = "json_each(?) AS wanted CROSS JOIN memories"
		prefix = "memories.id=wanted.value AND "
		args = append([]any{raw}, args...)
	}
	now := "julianday('now')"
	if clock != nil {
		if input.SceneID != clock.scene || input.PersonID != clock.person || input.Simulation || !input.SceneOnly {
			return "", nil, errors.New("assertion_people_clock_scope")
		}
		if !clock.unknownSQL {
			now = "?"
			args = append(args, clock.sqlAt, clock.sqlAt)
		}
	}
	return from + " WHERE " + prefix + scope + visibilityStart + now + visibilityEnd + now + ")", args, nil
}

// MemoryListCandidates applies source SQLite filters without granting authority.
// All rows are materialized and closed before support traversal starts.
func (r *Reader) MemoryListCandidates(input ListRead) ([]*Object, error) {
	return r.memoryListCandidates(input, nil)
}

// ProfileCandidates additionally checks identity against the actual SQL key.
// The proof reader normally looks up the record again by its JSON id; only
// a matched root in this snapshot may reuse that specific record.
func (r *Reader) ProfileCandidates(input ListRead) ([]*Object, bool, error) {
	matched := true
	rows, err := r.memoryListCandidates(input, &matched)
	return rows, matched, err
}

func (r *Reader) memoryListCandidates(input ListRead, matched *bool) (out []*Object, err error) {
	if err = r.ready(); err != nil {
		return nil, err
	}
	out = []*Object{}
	from, args, err := r.clock.memoryListFrom(input)
	if err != nil || from == "" {
		return out, err
	}
	fields := "memories.value"
	if matched != nil {
		fields += ",memories.id"
	}
	rows, err := r.query("SELECT "+fields+" FROM "+from+" ORDER BY memories.rowid DESC", args...)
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
		var raw string
		var key any
		if matched != nil {
			err = rows.Scan(&raw, &key)
		} else {
			err = rows.Scan(&raw)
		}
		if err != nil {
			return nil, err
		}
		v, e := jsjson.Parse(raw)
		if e != nil {
			return nil, e
		}
		o, ok := v.(*Object)
		if !ok {
			return nil, errors.New("assertion_record_object_required")
		}
		if matched != nil && *matched {
			id, ok := get(o, "id").(string)
			stored, isText := key.(string)
			*matched = ok && isText && id == stored
		}
		out = append(out, o)
	}
	err = rows.Err()
	return
}
