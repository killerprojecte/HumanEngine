package memoryservice

import (
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/profileidentity"
)

func (n *peopleNames) primeDirectory(counts []assertions.PersonMemoryCount) error {
	if len(counts) < 64 || !n.reader.UsesPinnedRead() {
		return nil
	}
	const stride = 96
	ids := make([]string, 0, stride)
	for start := 0; start < len(counts); start += stride {
		chunk := counts[start:min(start+stride, len(counts))]
		ids = ids[:0]
		for _, row := range chunk {
			ids = append(ids, row.PersonID)
		}
		profiles, err := n.reader.PinnedPersonPresentationInputs(n.scene, ids)
		for _, person := range ids {
			if profiles == nil || err != nil {
				// Fall back per person in the original display order; this
				// also preserves validation error ordering across batches.
				if err := n.set(new(Object), "displayName", person); err != nil {
					return err
				}
				continue
			}
			if raw, present := profiles[person]; present {
				profile, err := jsjson.Parse(raw)
				if err != nil {
					return err
				}
				name, _, err := profileidentity.DisplayName(value(object(profile), "senderDisplayName"))
				if err != nil {
					return err
				}
				n.names[person] = name
			} else {
				n.names[person] = ""
			}
		}
	}
	return nil
}
