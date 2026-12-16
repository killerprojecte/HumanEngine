package memoryservice

import (
	"bytes"
	"errors"
	"slices"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/topiccollation"
)

type adminPageRow struct {
	raw, id, time string
	scene, person string
	hasTime       bool
}

// adminTypedPage covers only the ordinary unfiltered list. Preserve the
// source's eager grammar and revision checks, but keep a compact list for
// ranking and only allocate presentation rows for the selected page.
func (a *AdminRead) adminTypedPage(r *assertions.Reader, q AdminPageQuery, locale *topiccollation.RequestedLocale) ([]byte, error) {
	list := []adminPageRow{}
	ids := []string{}
	err := r.WalkAdminValues(func(raw string) error {
		record, err := jsjson.ParseObjectFields(raw, func(key string) bool {
			return key == "id" || key == "internalUse" || key == "learnedAt" || q.PageLabels && key == "scope"
		})
		if err != nil {
			return err
		}
		if truthy(value(record, "internalUse")) {
			return nil
		}
		row := adminPageRow{raw: raw}
		id, ok := value(record, "id").(string)
		if !ok {
			return errors.New("assertion_record_id_required")
		}
		row.id = id
		row.time, row.hasTime = value(record, "learnedAt").(string)
		if q.PageLabels {
			scope := object(value(record, "scope"))
			if text(scope, "kind") == "scene" {
				row.scene, row.person = text(scope, "sceneId"), text(scope, "personId")
			}
		}
		list, ids = append(list, row), append(ids, id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	states, err := r.AdminStates(ids)
	if err != nil {
		return nil, err
	}
	type position struct {
		i   int
		key []byte
	}
	rank := make([]position, len(list))
	if len(list) > 1 {
		var last string
		var previous []byte
		for i, row := range list {
			if !row.hasTime {
				return nil, errors.New("memory_admin_learned_at_required")
			}
			if i == 0 || row.time != last {
				previous, err = locale.SortKey(row.time)
				if err != nil {
					return nil, err
				}
				last = row.time
			}
			rank[i] = position{i, previous}
		}
		slices.SortStableFunc(rank, func(a, b position) int { return bytes.Compare(b.key, a.key) })
	}
	count := len(list)
	pages := count / q.Limit
	if count%q.Limit != 0 {
		pages++
	}
	page := int(min(q.Page, int64(max(1, pages))))
	start := (page - 1) * q.Limit
	items := make([]any, 0, min(q.Limit, count-start))
	type pair struct{ scene, person string }
	visible := map[pair]bool{}
	for _, p := range rank[start:min(start+q.Limit, count)] {
		row := list[p.i]
		raw, err := jsjson.Parse(row.raw)
		if err != nil {
			return nil, err
		}
		record := raw.(*Object) // validated before ranking
		if err = setAdminRevision(record, states[p.i]); err != nil {
			return nil, err
		}
		items = append(items, record)
		if q.PageLabels && row.scene != "" && row.person != "" {
			visible[pair{row.scene, row.person}] = true
		}
	}
	var records []any
	if len(visible) > 0 {
		for _, row := range list {
			if visible[pair{row.scene, row.person}] {
				scope := personObject("kind", "scene", "sceneId", row.scene, "personId", row.person)
				records = append(records, personObject("id", row.id, "scope", scope))
			}
		}
	}
	return a.finishAdminPage(r, q, records, items, []any{}, count, count, page)
}
