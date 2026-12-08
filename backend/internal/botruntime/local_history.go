package botruntime

// LocalHistory projects only the recent tail. The proof sidecar is keyed by the
// exact owned output row so sorting and last-wins dedup cannot move its links.
func (r *Runtime) LocalHistory(sceneID string, mediaEnabled bool) ([]*Object, map[*Object]DisplayImageLinks, error) {
	page, err := r.LocalHistoryPage(sceneID, "", mediaEnabled)
	return page.Items, page.ImageLinks, err
}

// LocalHistoryPage uses an exclusive message ID within the scene's retained
// order. If the anchor has expired there cannot be a retained older prefix.
func (r *Runtime) LocalHistoryPage(sceneID, cursor string, mediaEnabled bool) (BrowserHistory, error) {
	reason := "local_history_window"
	page := BrowserHistory{Items: []*Object{}, Coverage: "partial", Reason: &reason}
	s := r.state(sceneID)
	if s == nil {
		return page, nil
	}
	v := r.trimPublished(s)
	if v.history == nil {
		return page, nil
	}
	block := v.history
	index := len(block.records) - 1
	count := v.history.count
	if cursor != "" {
		for ; block != nil; block = block.previous {
			for index = len(block.records) - 1; index >= 0; index-- {
				count--
				if idOf(block.records[index].body) == cursor {
					break
				}
			}
			if index >= 0 {
				index--
				break
			}
		}
		if block == nil {
			return page, nil
		}
	}
	// Allocate the link positions only for rows carrying actual proofs.
	rows := make([]*Object, min(count, BrowserHistoryWindow))
	type positionedLink struct {
		at    int
		proof DisplayImageLinks
	}
	var eligible []positionedLink
	linker := browserImageLinker{runtime: r, scene: v.scene}
	var recalled []string
	at := len(rows)
	for block != nil && at > 0 {
		for ; index >= 0 && at > 0; index-- {
			record := block.records[index]
			at--
			rows[at] = record.body
			id := idOf(record.body)
			if v.recalled[id] {
				recalled = append(recalled, id)
			} else if mediaEnabled && record.displayMedia != nil {
				if proof := linker.links(record.displayMedia); proof != (DisplayImageLinks{}) {
					eligible = append(eligible, positionedLink{at, proof})
				}
			}
		}
		block = block.previous
		if block != nil {
			index = len(block.records) - 1
		}
	}
	if count > len(rows) {
		id := idOf(rows[0])
		page.NextCursor = &id
	}
	out, bound, err := r.projectBrowserDisplay(v.scene, rows, recalled, len(eligible) != 0)
	if err != nil {
		return BrowserHistory{}, err
	}
	for _, row := range out {
		_ = row.Set("origin", "history")
	}
	var links map[*Object]DisplayImageLinks
	if bound {
		links = make(map[*Object]DisplayImageLinks, len(eligible))
		for _, link := range eligible {
			links[out[link.at]] = link.proof
		}
	}
	page.Items, page.ImageLinks = out, links
	return page, nil
}
