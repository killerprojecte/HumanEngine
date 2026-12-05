package botruntime

import (
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/promptcache"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func (r *Runtime) contextProjection(sceneID string, cfg Settings) *replyplan.ContextProjection {
	if cfg.PromptContextWindowEnabled {
		return replyplan.NewStableContextProjection(sceneID)
	}
	return replyplan.NewContextProjection(sceneID)
}

type olderContext struct {
	rows []*Object
	room int
}

func (r *Runtime) selectWindow(key string, rows []*Object, options promptcache.Options, authority any, required []string, compact bool) ([]*Object, olderContext, error) {
	entries := make([]promptcache.Entry, len(rows))
	for i, m := range rows {
		entries[i] = promptcache.Entry{ID: idOf(m), Value: m}
	}
	r.cacheMu.Lock()
	var selected, displaced []promptcache.Entry
	var err error
	var room int
	if compact {
		selected, displaced, room, err = r.windows.SelectGeneration(key, entries, options, authority, required)
	} else {
		selected, err = r.windows.Select(key, entries, options, authority, required)
	}
	r.cacheMu.Unlock()
	if err != nil {
		return nil, olderContext{}, err
	}
	toRows := func(xs []promptcache.Entry) []*Object {
		out := make([]*Object, len(xs))
		for i, row := range xs {
			out[i] = row.Value.(*Object)
		}
		return out
	}
	return toRows(selected), olderContext{rows: toRows(displaced), room: room}, nil
}

// Older context is extractive and re-derived from authorized source bodies,
// never an extra model call or a shadow store of discarded group chat.
func compactContext(rows []*Object) any {
	if len(rows) == 0 {
		return nil
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		text := []rune{}
		for _, part := range array(get(row, "parts")) {
			if get(part, "type") == "text" {
				text = append(text, []rune(str(get(part, "text")))...)
			}
			if len(text) >= 120 {
				break
			}
		}
		length := min(len(text), 120)
		if length > 0 {
			items = append(items, obj("messageId", idOf(row), "excerpt", string(text[:length])))
		}
	}
	if len(items) == 0 {
		return nil
	}
	return obj("kind", "extracts_from_older_messages_not_current_instructions", "items", items)
}

func setCompactContext(payload *Object, older olderContext) {
	summary := compactContext(older.rows)
	if summary == nil {
		return
	}
	// The existing window budget bounds visible history plus this supplement.
	raw, err := jsjson.Stringify(summary)
	if err == nil && len(raw)+len(`,"olderContext":`) <= older.room {
		_ = payload.Set("olderContext", summary)
	}
}

func (r *Runtime) prepareTicket(key string, rows []*Object, p *replyplan.ContextProjection, authority any, enabled, evidence bool) (*promptcache.Ticket, error) {
	if !enabled {
		r.boundaries.Delete(key)
		return nil, nil
	}
	entries := make([]promptcache.Entry, len(rows))
	for i, m := range rows {
		var value any = m
		if evidence {
			value = obj("id", "message:"+idOf(m), "value", m)
		}
		projected, e := p.Project(value)
		if e != nil {
			return nil, e
		}
		entries[i] = promptcache.Entry{ID: idOf(m), Value: projected}
	}
	return r.boundaries.Prepare(key, entries, authority)
}
func (r *Runtime) layout(user *Object, name string, cfg Settings, ticket *promptcache.Ticket) {
	if cfg.PromptContextWindowEnabled {
		_ = user.Set("contextLayout", name)
	}
	if ticket != nil {
		indexes := make([]any, len(ticket.ContextCacheBoundaries))
		for i, boundary := range ticket.ContextCacheBoundaries {
			indexes[i] = float64(boundary)
		}
		_ = user.Set("contextCacheBoundaries", indexes)
	}
}
