package promptcache

// SelectGeneration returns the normal bounded window and a fixed set of
// displaced source rows. Only digests are retained. The caller must supply
// freshly authorized rows on every turn; a missing or changed summary source
// invalidates the complete summary rather than returning a stale excerpt.
func (w *Windows) SelectGeneration(key string, current []Entry, o Options, authority any, requiredIDs []string) (selected, displaced []Entry, remainingBytes int, err error) {
	previous, hadPrevious := w.windows.get(key)
	selected, err = w.Select(key, current, o, authority, requiredIDs)
	if err != nil || !hadPrevious || len(selected) == 0 || len(previous.entries) == 0 {
		return
	}
	next, ok := w.windows.get(key)
	if !ok || next.signature != previous.signature || previous.entries[0].id == selected[0].ID && len(previous.compacted) == 0 {
		return
	}
	// Current is ordered before window selection. Rows after the head of the
	// next generation must never appear in the older summary.
	sources := make(map[string]Entry)
	oldAt := -1
	stop := 0
	for ; stop < len(current) && current[stop].ID != selected[0].ID; stop++ {
		e := current[stop]
		if e.ID == previous.entries[0].id {
			oldAt = stop
		}
		sources[e.ID] = e
	}
	matchesCurrent := func(ds []digestEntry) bool {
		for _, d := range ds {
			entry, found := sources[d.id]
			if !found {
				return false
			}
			h, _, err := digest(entry.Value)
			if err != nil || h != d.hash {
				return false
			}
		}
		return true
	}
	if matchesCurrent(previous.compacted) {
		next.compacted = append([]digestEntry(nil), previous.compacted...)
	}
	if oldAt >= 0 {
		// An ordinary high-water rotation drops a prefix of the previous
		// window. The compressed segment is not formed from arbitrary older
		// rows, reordered topics or changed records.
		end := min(stop-oldAt, len(previous.entries))
		start := max(0, end-4)
		oldAt += start
		{
			old := previous.entries[start:end]
			sameOrder := true
			for i, row := range old {
				sameOrder = sameOrder && current[oldAt+i].ID == row.id
			}
			if sameOrder && matchesCurrent(old) {
				next.compacted = append(next.compacted, old...)
				next.compacted = next.compacted[suffix(len(next.compacted), 4):]
			}
		}
	}
	w.windows.set(key, next)
	for _, d := range next.compacted {
		displaced = append(displaced, sources[d.id])
	}
	if len(displaced) > 0 {
		remainingBytes = o.MaxBytes - 2 - max(0, len(next.entries)-1)
		for _, e := range next.entries {
			remainingBytes -= e.bytes
		}
	}
	return
}
