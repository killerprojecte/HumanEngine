package assertionauthority

import (
	"errors"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

// Snapshot memoization covers repeat raw input lookups only. It never retains a
// support decision, validity time, or row outside the pinned SQL transaction.
// Scope still gates every hit; publication independently checks revocation and
// authority stamps before emitting. Runtime writes use the original ports.
type snapshotReads struct {
	readPort
	records        map[string]*Object
	revisions      map[revisionKey]*Object
	recordSlots    parentSlots[string]
	revisionSlots  parentSlots[revisionKey]
	states         map[string]assertions.State
	recalls        map[messageKey]bool
	scenes         map[string]*Object
	directoryProof map[string]*visibilityProof
	directoryRoots map[string]directoryRoot
	rootSlots      parentSlots[string]
}
type revisionKey struct {
	id, scope string
	version   float64
}
type messageKey struct{ scene, id string }

type snapshotSources struct {
	sourcePort
	scope      readPort
	registered map[messageKey]*sourceevents.Metadata
}

func newSnapshotPorts(r readPort, sources sourcePort) (*snapshotReads, *snapshotSources) {
	return &snapshotReads{
		readPort: r, records: make(map[string]*Object), revisions: make(map[revisionKey]*Object),
		states: make(map[string]assertions.State), recalls: make(map[messageKey]bool), scenes: make(map[string]*Object),
	}, &snapshotSources{sourcePort: sources, scope: r, registered: make(map[messageKey]*sourceevents.Metadata)}
}

// A 65-parent cycle defeats both a 64-key FIFO and a full reset. Keep a
// rolling quarter for short bursts, refreshing one longer-lived slot per
// lap so an early scan cannot monopolize the snapshot. Slots only hold
// keys for eviction; the number of retained records/revisions is unchanged.
type parentSlots[K comparable] struct {
	keys []K
	next uint
}

func (s *parentSlots[K]) insert(key K, limit int) (old K, full bool) {
	if len(s.keys) < limit {
		s.keys = append(s.keys, key)
		return old, false
	}
	recent := uint(limit / 4)
	slot := s.next % (recent + 1)
	if slot == recent {
		slot += s.next / (recent + 1) % (uint(limit) - recent)
	}
	s.next++
	old, s.keys[slot] = s.keys[slot], key
	return old, true
}

func snapshotInput[K comparable, V any](p readPort, cache map[K]V, key K, limit int, slots *parentSlots[K], read func() (V, error)) (zero V, err error) {
	if err := p.AssertReady(); err != nil {
		return zero, err
	}
	if value, ok := cache[key]; ok {
		return value, nil
	}
	value, err := read()
	// A NaN revision is non-reflexive: once inserted it could never be evicted.
	if err == nil && key == key {
		if slots != nil {
			if victim, full := slots.insert(key, limit); full {
				delete(cache, victim)
			}
		} else if len(cache) >= limit {
			clear(cache)
		}
		cache[key] = value
	}
	return value, err
}
func (s *snapshotReads) Record(id string) (*Object, error) {
	return snapshotInput(s.readPort, s.records, id, 64, &s.recordSlots, func() (*Object, error) { return s.readPort.Record(id) })
}
func (s *snapshotReads) Revision(id string, v float64, scope string) (*Object, error) {
	return snapshotInput(s.readPort, s.revisions, revisionKey{id, scope, v}, 64, &s.revisionSlots, func() (*Object, error) { return s.readPort.Revision(id, v, scope) })
}
func (s *snapshotReads) State(id string) (assertions.State, error) {
	return snapshotInput(s.readPort, s.states, id, 256, nil, func() (assertions.State, error) { return s.readPort.State(id) })
}
func (s *snapshotReads) Recalled(scene, id string) (bool, error) {
	return snapshotInput(s.readPort, s.recalls, messageKey{scene, id}, 512, nil, func() (bool, error) { return s.readPort.Recalled(scene, id) })
}
func (s *snapshotReads) Scene(id string) (*Object, error) {
	return snapshotInput(s.readPort, s.scenes, id, 32, nil, func() (*Object, error) { return s.readPort.Scene(id) })
}
func (s *snapshotSources) Registered(scene, id string) (*sourceevents.Metadata, error) {
	return snapshotInput(s.scope, s.registered, messageKey{scene, id}, 512, nil, func() (*sourceevents.Metadata, error) {
		return s.sourcePort.Registered(scene, id)
	})
}

// RegisteredSourceHead returns a fresh JSON value for computing a workspace
// qualification hash. It shares raw registration inputs with the authority,
// not an eligibility decision, and never exposes a mutable cached object.
func (a *Authority) RegisteredSourceHead(scene, message string) (*Object, error) {
	if err := a.read.CheckScope(); err != nil {
		return nil, err
	}
	head, err := a.events.Registered(scene, message)
	if err != nil || head == nil {
		return nil, err
	}
	return head.Value(), nil
}

type visibilityProof struct {
	raw           string
	bytes         int
	found, parsed bool
	value         []any
	err           error
}

// PrimeDirectoryProofs is an optional I/O prefetch. Parsing aids source
// discovery, but errors are surfaced only if qualification reaches that row.
// Parsed bodies remain private while memoized. A matched profile may
// transfer an already-current proof only after detaching it from this memo.
func (a *Authority) PrimeDirectoryProofs(ids []string) {
	memo, enabled := a.read.(*snapshotReads)
	if !enabled {
		return
	}
	memo.directoryProof = nil
	r, ok := memo.readPort.(*assertions.Reader)
	if !ok {
		return
	}
	bodies, err := r.DirectoryProofBodies(ids)
	if err != nil {
		return
	}
	memo.directoryProof = make(map[string]*visibilityProof, len(ids))
	seen := make(map[sourceevents.SnapshotPair]bool)
	pairs := make([]sourceevents.SnapshotPair, 0, len(ids))
	for _, id := range ids {
		if _, ok := memo.directoryProof[id]; ok {
			continue
		}
		raw, found := bodies[id]
		item := &visibilityProof{raw: raw, bytes: len(raw), found: found}
		memo.directoryProof[id] = item
		for _, proof := range item.parse() {
			for _, source := range getProofSourcesForPrefetch(proof) {
				pair := sourceevents.SnapshotPair{SceneID: str(get(source, "sceneId")), MessageID: str(get(source, "messageId"))}
				if len(pairs) >= 192 || seen[pair] || pair.SceneID == "" || pair.MessageID == "" {
					continue
				}
				if encoded, err := jsjson.UTF8Text(pair.SceneID); err != nil || encoded != pair.SceneID {
					continue
				}
				if encoded, err := jsjson.UTF8Text(pair.MessageID); err != nil || encoded != pair.MessageID {
					continue
				}
				seen[pair] = true
				pairs = append(pairs, pair)
			}
		}
	}
	if events, ok := a.events.(*snapshotSources); ok {
		if v, ok := events.sourcePort.(*sourceevents.View); ok {
			_ = v.PrimePinnedSourcePairs(pairs)
		}
	}
	if len(pairs) == 0 {
		return
	}
	if results, err := r.DirectoryRecallSnapshot(pairs); err == nil {
		if len(memo.recalls)+len(results) > 512 {
			clear(memo.recalls)
		}
		for pair, recalled := range results {
			memo.recalls[messageKey{pair.SceneID, pair.MessageID}] = recalled
		}
	}
}

func getProofSourcesForPrefetch(proof any) []any {
	values, _ := get(proof, "sources").([]any)
	return values
}

func (item *visibilityProof) parse() []any {
	if !item.parsed {
		item.parsed = true
		if item.found {
			var value any
			value, item.err = jsjson.Parse(item.raw)
			if item.err == nil {
				var ok bool
				item.value, ok = value.([]any)
				if !ok {
					item.err = errors.New("assertion_supports_array_required")
				}
			}
		} else {
			item.value = []any{}
		}
		item.raw = ""
	}
	return item.value
}

func (a *Authority) visibilityProofs(id string) ([]any, error) {
	if memo, ok := a.read.(*snapshotReads); ok {
		if item, present := memo.directoryProof[id]; present {
			if err := a.read.CheckScope(); err != nil {
				return nil, err
			}
			return item.parse(), item.err
		}
	}
	proofs, err := a.read.Proofs(id)
	if err == nil {
		if memo, ok := a.read.(*snapshotReads); ok && memo.directoryProof != nil && len(memo.directoryProof) < 128 {
			memo.directoryProof[id] = &visibilityProof{parsed: true, value: proofs}
		}
	}
	return proofs, err
}
