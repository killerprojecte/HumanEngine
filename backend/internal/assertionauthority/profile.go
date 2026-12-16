package assertionauthority

// ProfileProjection belongs to one ProfileCandidates selection whose SQL
// keys matched the decoded roots. Its evidence never crosses snapshots.
// Defer all observation/codec work until the source filter has completed.
type ProfileProjection struct {
	a         *Authority
	current   map[*Object][]any
	remaining int
}

func (a *Authority) MatchedProfileProjection() *ProfileProjection {
	// Retain at most one extra raw proof batch across the two list phases.
	// Larger or unrecognized inputs take the ordinary traversal, never truncation.
	return &ProfileProjection{a: a, current: make(map[*Object][]any), remaining: 2 << 20}
}

func (p *ProfileProjection) Current(record *Object) (bool, error) {
	a := p.a
	m, pinned := a.read.(*snapshotReads)
	if !pinned || a.clock == nil || get(get(record, "scope"), "kind") != "scene" {
		return a.SupportedAndCurrent(record)
	}
	item := m.directoryProof[str(get(record, "id"))]
	if item == nil || !item.parsed || item.err != nil {
		return a.SupportedAndCurrent(record)
	}
	current, handled, e := a.directCurrent(record)
	if !handled && e == nil {
		current, e = a.SupportedAndCurrent(record)
	}
	// Either there is no proof to filter, or one current source and exact,
	// untimed, source-free manual ancestors imply that both the history and
	// current filters retain this single proof. All other cases still use
	// SanitizeWithProofs, including alternate proofs and timed parents.
	if current && e == nil && (len(item.value) == 0 || handled && item.bytes > 0 && item.bytes <= p.remaining) {
		p.current[record] = item.value
		p.remaining -= item.bytes
	}
	return current, e
}

func (p *ProfileProjection) HasProofInputs(record *Object) bool {
	_, ok := p.current[record]
	return ok && p.a.read.CheckScope() == nil
}

func (p *ProfileProjection) Sanitize(record *Object) (*Object, []any, error) {
	if proofs, ok := p.current[record]; ok {
		if e := p.a.read.CheckScope(); e != nil {
			return nil, nil, e
		}
		delete(p.current, record)
		// Ownership of the proof now passes to the projection, not the memo.
		delete(p.a.read.(*snapshotReads).directoryProof, str(get(record, "id")))
		return p.a.projectCurrentRecord(record, proofs)
	}
	return p.a.SanitizeWithProofs(record)
}
