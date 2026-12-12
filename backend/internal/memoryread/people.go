package memoryread

import (
	"cmp"
	"slices"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertionauthority"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

// ScenePersonCounts emits identities and counts only. Evidence-bearing rows
// always pass through the same current authority checks as other memory reads.
func (s *Service) ScenePersonCounts(scene string) ([]assertions.PersonMemoryCount, error) {
	counts, remaining, err := s.reader.DirectoryInputs(scene)
	if err != nil {
		return nil, err
	}
	if len(remaining) != 0 {
		byID := make(map[string]int, len(counts))
		for i, c := range counts {
			byID[c.PersonID] = i
		}
		err = s.reader.WithSupportReadStatements(func(r *assertions.Reader) error {
			a, err := assertionauthority.New(r, s.options)
			if err != nil {
				return err
			}
			// DirectoryInputs has closed its SQL cursor. Only decode one batch
			// while verifying current supports; no authorization survives the read.
			decoded := make([]*assertions.Object, len(remaining[0]))
			ids := make([]string, 0, len(decoded))
			for index, batch := range remaining {
				ids = ids[:0]
				for j, row := range batch {
					record, err := row.Decode()
					if err != nil {
						return err
					}
					decoded[j] = record
					if !r.UsesPinnedRead() {
						continue
					}
					lineage, _ := record.Get("lineageStatus")
					if lineage != "verified" {
						continue
					}
					id, _ := record.Get("id")
					if value, ok := id.(string); ok && value != "" {
						if _, err := jsjson.UTF8Text(value); err == nil {
							ids = append(ids, value)
						}
					}
				}
				if r.UsesPinnedRead() {
					a.PrimeDirectoryProofs(ids)
				}
				for j, row := range batch {
					record := decoded[j]
					ok, err := a.Supported(record)
					if err != nil {
						return err
					}
					if !ok {
						continue
					}
					ok, err = a.CurrentApplicable(record)
					if err != nil {
						return err
					}
					if !ok {
						continue
					}
					person := scenePerson(record, scene)
					if person == "" {
						continue
					}
					i, seen := byID[person]
					if !seen {
						byID[person] = len(counts)
						counts = append(counts, assertions.PersonMemoryCount{PersonID: person, Count: 1, NewestRowID: row.RowID})
						continue
					}
					counts[i].Count++
					counts[i].NewestRowID = max(counts[i].NewestRowID, row.RowID)
				}
				clear(decoded[:len(batch)])
				remaining[index] = nil
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	// The display collation falls back to original occurrence order for ties.
	slices.SortFunc(counts, func(a, b assertions.PersonMemoryCount) int { return cmp.Compare(b.NewestRowID, a.NewestRowID) })
	return counts, nil
}

func scenePerson(record *assertions.Object, scene string) string {
	scope, _ := record.Get("scope")
	o, ok := scope.(*assertions.Object)
	if !ok {
		return ""
	}
	kind, _ := o.Get("kind")
	id, _ := o.Get("sceneId")
	person, _ := o.Get("personId")
	if kind != "scene" || id != scene {
		return ""
	}
	p, _ := person.(string)
	return p
}
