package assertionauthority

import "github.com/killerprojecte/HumanEngine/backend/internal/assertions"

// DirectoryCurrent combines the two ordinary checks for the scene directory.
// Only a pinned, single-proof leaf with direct, source-free, untimed manual
// inputs admits the shortcut. A directory count never authorizes a profile.
func (a *Authority) DirectoryCurrent(record *Object) (bool, error) {
	if result, handled, e := a.directCurrent(record); handled || e != nil {
		return result, e
	}
	return a.SupportedAndCurrent(record)
}

// directCurrent checks the proof itself. It does not consult a directory
// result or make any decision about which evidence may be exposed.
func (a *Authority) directCurrent(record *Object) (bool, bool, error) {
	if memo, ok := a.read.(*snapshotReads); ok && memo.directoryProof != nil &&
		get(record, "lineageStatus") == "verified" && get(record, "status") == "active" &&
		!has(record, "validFrom") && !has(record, "validUntil") && !has(record, "internalUse") {
		return a.directDirectoryProof(memo, record)
	}
	return false, false, nil
}

func (a *Authority) SupportedAndCurrent(record *Object) (bool, error) {
	supported, err := a.Supported(record)
	if !supported || err != nil {
		return false, err
	}
	return a.CurrentApplicable(record)
}

// Retain the two scopes and version inputs of simple roots in this snapshot,
// not the parent records, child-scoped decisions or an authorization result.
type directoryRoot struct {
	live, retained *Object
	state          assertions.State
}

func manualDirectoryScope(record *Object, id string) *Object {
	sources, ok := get(record, "sources").([]any)
	if !ok || len(sources) != 0 || get(record, "id") != id || get(record, "origin") != "manual" ||
		get(record, "status") != "active" || has(record, "lineageStatus") || has(record, "internalUse") ||
		has(record, "validFrom") || has(record, "validUntil") {
		return nil
	}
	scope := object(get(record, "scope"))
	if get(scope, "kind") != "scene" || str(get(scope, "sceneId")) == "" {
		return nil
	}
	// Keep only canonical, compact scope values, never unknown nested fields.
	if scope.Len() == 2 || scope.Len() == 3 && str(get(scope, "personId")) != "" {
		return scope
	}
	return nil
}

func (m *snapshotReads) directDirectoryRoot(scope *Object, ref *Object) (bool, error) {
	id := str(get(ref, "id"))
	root, hit := m.directoryRoots[id]
	if hit {
		if e := m.AssertReady(); e != nil {
			return false, e
		}
	} else {
		record, e := m.Record(id)
		if e != nil {
			return false, e
		}
		root.live = manualDirectoryScope(record, id)
		if root.live == nil || !ParentScopeAllows(scope, root.live) {
			return false, nil
		}
		root.state, e = m.State(id)
		if e != nil {
			return false, e
		}
	}
	if (hit && !ParentScopeAllows(scope, root.live)) || root.state.Deleted ||
		float64(root.state.Version) != get(ref, "version") || float64(root.state.DeletionEpoch) != get(ref, "deletionEpoch") {
		return false, nil
	}
	if !hit {
		revision, e := m.Revision(id, float64(root.state.Version), scopeKey(root.live))
		if e != nil {
			return false, e
		}
		root.retained = manualDirectoryScope(object(get(revision, "record")), id)
		if root.retained == nil {
			return false, nil
		}
		if m.directoryRoots == nil {
			m.directoryRoots = make(map[string]directoryRoot)
		}
		if victim, full := m.rootSlots.insert(id, 512); full {
			delete(m.directoryRoots, victim)
		}
		m.directoryRoots[id] = root
	}
	return ParentScopeAllows(scope, root.retained), nil
}

func (a *Authority) directDirectoryProof(m *snapshotReads, record *Object) (bool, bool, error) {
	if e := a.read.CheckScope(); e != nil {
		return false, false, e
	}
	id := str(get(record, "id"))
	scope := object(get(record, "scope"))
	if id == "" || get(scope, "kind") != "scene" || str(get(scope, "sceneId")) == "" || str(get(scope, "personId")) == "" || scope.Len() != 3 {
		return false, false, nil
	}
	item := m.directoryProof[id]
	if item == nil {
		return false, false, nil
	}
	proofs := item.parse()
	if len(proofs) != 1 || item.err != nil {
		return false, false, nil
	}
	proof := object(proofs[0])
	parents, _ := get(proof, "parents").([]any)
	sources, _ := get(proof, "sources").([]any)
	if len(sources) != 1 || len(parents) < 1 || len(parents) > 2 || truthy(get(proof, "invalidatedBy")) || ParentBindingState(proof) != "bound" {
		return false, false, nil
	}
	source := object(sources[0])
	if source == nil {
		return false, false, nil
	}
	// Preserve Supported's short-circuit: a recalled source must not read
	// even a malformed parent. This fixed depth cannot exhaust either budget.
	recalled, e := a.recalled(source)
	if e != nil || recalled {
		return false, true, e
	}
	for _, v := range parents {
		if v == id {
			return false, false, nil
		}
		root, e := m.directDirectoryRoot(scope, parentReference(proof, str(v)))
		if e != nil || !root {
			return false, false, e
		}
	}
	// All visited records are untimed. Preserve injected observation clocks.
	if a.options.NowMillis != nil {
		a.options.NowMillis()
	}
	ok, e := a.DomainSourceCurrent(source)
	return ok, true, e
}
