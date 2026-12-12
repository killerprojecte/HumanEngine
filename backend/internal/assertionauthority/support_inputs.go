package assertionauthority

import (
	"unicode/utf8"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

const supportChunkSize = 96

// These are raw inputs, not qualification decisions. Only AnalyzeSupported owns
// this adapter, on a synchronous borrowed snapshot or write child with no calls
// out to a mutator. Drop all inputs between chunks, and retain the same business
// readiness checks as the corresponding individual Reader lookups on every hit.
type supportInputs struct {
	*assertions.Reader
	pairs     []sourceevents.SnapshotPair
	recalls   map[sourceevents.SnapshotPair]bool
	proofs    map[string]*visibilityProof
	records   map[string]*Object
	states    map[string]assertions.State
	revisions map[revisionKey]*Object
}

func (p *supportInputs) prime(records []*Object) {
	*p = supportInputs{Reader: p.Reader}
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if record != nil {
			id := str(get(record, "id"))
			// An unpaired surrogate is recoded at the SQLite binding, so leave
			// noncanonical keys to the individual Reader.
			if utf8.ValidString(id) {
				ids = append(ids, id)
			}
		}
	}
	raw, err := p.SupportProofBodies(ids)
	if err != nil || raw == nil {
		return // Fall back in the original traversal order.
	}
	p.records = make(map[string]*Object)
	p.states = make(map[string]assertions.State)
	p.revisions = make(map[revisionKey]*Object)
	p.proofs = make(map[string]*visibilityProof, len(ids))
	p.pairs = make([]sourceevents.SnapshotPair, 1, len(ids)+1)
	for _, id := range ids {
		if _, seen := p.proofs[id]; seen {
			continue
		}
		body, found := raw[id]
		item := &visibilityProof{raw: body, found: found}
		p.proofs[id] = item
		// Source discovery cannot surface errors ahead of the ordinary DFS.
		// Leave the first slot free for the first actually requested source.
		if len(p.pairs) == 192 {
			continue
		}
		for _, proof := range item.parse() {
			for _, src := range getProofSourcesForPrefetch(proof) {
				if len(p.pairs) == 192 {
					break
				}
				pair := sourceevents.SnapshotPair{SceneID: str(get(src, "sceneId")), MessageID: str(get(src, "messageId"))}
				if utf8.ValidString(pair.SceneID) && utf8.ValidString(pair.MessageID) {
					p.pairs = append(p.pairs, pair)
				}
			}
		}
	}
}

func (p *supportInputs) Recalled(scene, id string) (bool, error) {
	pair := sourceevents.SnapshotPair{SceneID: scene, MessageID: id}
	if value, ok := p.recalls[pair]; ok {
		if e := p.AssertReady(); e != nil {
			return false, e
		}
		return value, nil
	}
	if len(p.pairs) > 1 && utf8.ValidString(scene) && utf8.ValidString(id) {
		p.pairs[0] = pair
		v, e := p.SupportRecalls(p.pairs)
		p.pairs = nil
		if e != nil {
			return false, e
		}
		p.recalls = v
		return v[pair], nil
	}
	return p.Reader.Recalled(scene, id)
}

func (p *supportInputs) Proofs(id string) ([]any, error) {
	if item := p.proofs[id]; item != nil {
		if e := p.CheckScope(); e != nil {
			return nil, e
		}
		return item.parse(), item.err
	}
	return p.Reader.Proofs(id)
}

func (p *supportInputs) Record(id string) (*Object, error) {
	if v, ok := p.records[id]; ok {
		if e := p.AssertReady(); e != nil {
			return nil, e
		}
		return v, nil
	}
	v, e := p.Reader.Record(id)
	if e == nil && p.records != nil && len(p.records) < 64 {
		p.records[id] = v
	}
	return v, e
}

func (p *supportInputs) State(id string) (assertions.State, error) {
	if v, ok := p.states[id]; ok {
		if e := p.CheckScope(); e != nil {
			return assertions.State{}, e
		}
		return v, nil
	}
	v, e := p.Reader.State(id)
	if e == nil && p.states != nil && len(p.states) < 64 {
		p.states[id] = v
	}
	return v, e
}

func (p *supportInputs) Revision(id string, version float64, scope string) (*Object, error) {
	key := revisionKey{id: id, scope: scope, version: version}
	if v, ok := p.revisions[key]; ok {
		if e := p.CheckScope(); e != nil {
			return nil, e
		}
		return v, nil
	}
	v, e := p.Reader.Revision(id, version, scope)
	if e == nil && key == key && p.revisions != nil && len(p.revisions) < 64 {
		p.revisions[key] = v
	}
	return v, e
}
