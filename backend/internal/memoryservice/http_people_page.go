package memoryservice

import (
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryread"
)

type peoplePage struct{ total, page, limit int }

func profilePageBounds(total int, requested int64, limit int) (peoplePage, int) {
	pages := total / limit
	if total%limit != 0 {
		pages++
	}
	page := int(min(max(1, requested), int64(max(1, pages))))
	return peoplePage{total: total, page: page, limit: limit}, (page - 1) * limit
}

func readPeopleProfileRecords(read *memoryread.Service, q PeopleQuery, input memoryread.Input, offset int) ([]*Object, map[*Object][]any, error) {
	evidence := map[*Object][]any{}
	load := read.ListWithProofs
	if q.Limit != 0 && input.IDs == nil {
		load = read.ListProfileCandidates
	}
	list, err := load(input, func(record *Object, proofs []any) {
		if offset+len(evidence) < 200 && text(peopleScope(record, q.SceneID), "personId") == q.PersonID {
			evidence[record] = proofs
		}
	})
	return list, evidence, err
}

func readPeopleProfilePage(r *assertions.Reader, read *memoryread.Service, q PeopleQuery, input memoryread.Input, names *peopleNames, compare func(string, string) (int, error)) ([]byte, error) {
	total, unconditional, err := r.UnconditionalProfileCount(input)
	if err != nil {
		return nil, err
	}
	if unconditional {
		page, offset := profilePageBounds(total, q.Page, q.Limit)
		input.IDs, err = r.ProfileSliceIDs(input, offset, page.limit)
		if err != nil {
			return nil, err
		}
		records, evidence, err := readPeopleProfileRecords(read, q, input, offset)
		if err != nil {
			return nil, err
		}
		return peopleProfile(q, records, evidence, names, compare, &page)
	}
	records, evidence, err := readPeopleProfileRecords(read, q, input, 0)
	if err != nil {
		return nil, err
	}
	// Scope fields must match the same view even if a legacy SQL key was stale.
	current := records[:0]
	for _, r := range records {
		if text(peopleScope(r, q.SceneID), "personId") == q.PersonID {
			current = append(current, r)
		}
	}
	page, offset := profilePageBounds(len(current), q.Page, q.Limit)
	return peopleProfile(q, current, evidence, names, compare, &page, offset, min(len(current), offset+page.limit))
}
