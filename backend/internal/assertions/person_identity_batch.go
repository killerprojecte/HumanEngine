package assertions

import (
	"errors"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

// PinnedPersonPresentationInputs gathers scene-local nickname inputs only.
// Missing keys are absent from a nonnil map. A nil map means the old reader
// must resolve this batch, preserving semantics for unusual keys or rows.
func (r *Reader) PinnedPersonPresentationInputs(scene string, people []string) (_ map[string]string, err error) {
	if !r.pinnedRead || len(people) == 0 || len(people) > 96 {
		return nil, nil
	}
	peopleByKey := make(map[string]string, len(people))
	args := make([]any, 0, len(people))
	for _, person := range people {
		key := "identity:" + scene + ":" + person
		bound, err := jsjson.UTF8Text(key)
		if err != nil || bound != key {
			return nil, nil
		}
		if _, found := peopleByKey[key]; !found {
			peopleByKey[key] = person
			args = append(args, key)
		}
	}
	rows, err := r.query("SELECT key,value FROM config WHERE key IN (?"+strings.Repeat(",?", len(args)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	out := make(map[string]string, len(people))
	remainingBytes := 2 << 20
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		person, found := peopleByKey[key]
		if _, duplicate := out[person]; !found || duplicate {
			return nil, nil
		}
		remainingBytes -= len(key) + len(raw)
		if remainingBytes < 0 {
			// Do not cap a response: let the original streaming lookups
			// process this unusually large set of presentation records.
			return nil, nil
		}
		out[person] = raw
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
