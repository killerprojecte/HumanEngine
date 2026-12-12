package assertions

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

type PersonMemoryCount struct {
	PersonID    string
	Count       int
	NewestRowID int64
}

const directoryBatchSize = 96

type RankedPersonRecord struct {
	RowID int64
	raw   string
}

// Decode uses the same JSON.parse semantics as the full memory read. The
// directory never authorizes from a subset of fields extracted by SQLite.
func (row RankedPersonRecord) Decode() (*Object, error) {
	value, e := jsjson.Parse(row.raw)
	if e != nil {
		return nil, e
	}
	record, ok := value.(*Object)
	if !ok {
		return nil, errors.New("assertion_record_object_required")
	}
	return record, nil
}

// DirectoryInputs aggregates unconditional, source-free manual roots. Their
// active/disputed status is checked by memoryListFrom. With no validity window,
// lineage proof or sources, the check has no dependent state to consult. Every
// other row remains a full input to the ordinary assertion authority.
func (r *Reader) DirectoryInputs(scene string) (prequalified []PersonMemoryCount, remaining [][]RankedPersonRecord, err error) {
	if err = r.ready(); err != nil {
		return
	}
	from, args, err := r.clock.memoryListFrom(ListRead{SceneID: scene, SceneOnly: true})
	if err != nil {
		return nil, nil, err
	}
	const person = `json_extract(value,'$.scope.personId')`
	// Use the exact schema predicates, so the two lanes can use
	// disjoint indexes. The proof-free lane needs no wall-clock reads.
	const predicate = "(" + recovery.DirectoryProofFreeSQL + ")"
	allArgs := append([]any{"scene:" + scene, scene, "scene:" + scene, scene}, args...)
	// Separate count and newest lookup. SQLite otherwise loads the table
	// payload for each increasing MAX(rowid) despite the covering index.
	const index = " INDEXED BY memories_directory_proof_free"
	const sceneTerm = " AND scope_key=? AND json_extract(value,'$.scope.sceneId')=?"
	rows, err := r.query("WITH counts AS (SELECT "+person+" AS person,COUNT(*) AS n FROM memories"+index+
		" WHERE "+predicate+"=1"+sceneTerm+" GROUP BY "+person+") "+
		"SELECT counts.person,counts.n,(SELECT rowid FROM memories"+index+" WHERE "+predicate+"=1"+sceneTerm+
		" AND "+person+"=counts.person ORDER BY rowid DESC LIMIT 1),NULL FROM counts"+
		" UNION ALL SELECT NULL,0,memories.rowid,memories.value FROM "+from+" AND "+predicate+"=0", allArgs...)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		err = errors.Join(err, rows.Close())
		if err != nil {
			prequalified, remaining = nil, nil
		}
	}()
	var scratch []byte
	for rows.Next() {
		var person, raw sql.NullString
		var v PersonMemoryCount
		if err = rows.Scan(&person, &v.Count, &v.NewestRowID, &raw); err != nil {
			return nil, nil, err
		}
		if !raw.Valid {
			v.PersonID = person.String
			prequalified = append(prequalified, v)
			continue
		}
		// Keep all root validation ahead of support traversal. Strict UTF-8
		// object syntax needs no materialization yet. Use the original parser
		// for non-standard inputs (including WTF-8) and its exact errors.
		row := RankedPersonRecord{v.NewestRowID, raw.String}
		scratch = append(scratch[:0], raw.String...)
		if !strings.HasPrefix(strings.TrimLeft(raw.String, " \r\n\t"), "{") ||
			!utf8.ValidString(raw.String) || !json.Valid(scratch) {
			if _, e := row.Decode(); e != nil {
				return nil, nil, e
			}
		}
		if len(remaining) == 0 || len(remaining[len(remaining)-1]) == directoryBatchSize {
			remaining = append(remaining, make([]RankedPersonRecord, 0, directoryBatchSize))
		}
		i := len(remaining) - 1
		remaining[i] = append(remaining[i], row)
	}
	return prequalified, remaining, rows.Err()
}
