package botruntime

import (
	"slices"
	"strings"
)

const messageSearchPrompt = "\nUse messages.search when an earlier group message matters and you have a distinctive literal phrase but no message ID. Prefer a short phrase actually used in the conversation. Do not search ordinary conversation or assume a bounded search is exhaustive."

var messageSearchTool = obj(
	"name", "messages.search",
	"effect", "read",
	"description", "Find exact text in retained messages in this group only, optionally by speaker. Coverage is partial; no matches do not establish that a message was never sent.",
	"inputSchema", obj("type", "object", "additionalProperties", false, "required", []any{"query"}, "properties", obj(
		"query", obj("type", "string", "minLength", float64(1), "description", "A short literal, case-sensitive phrase from the message, including Chinese characters or punctuation."),
		"userId", obj("type", "string", "description", "Optional speaker from this scene."),
		"limit", obj("type", "integer", "minimum", float64(1), "maximum", float64(30), "default", float64(20)),
	)),
)

func (r *Runtime) searchMessages(t *turn, args any) (any, error) {
	input, err := schemaValue(get(messageSearchTool, "inputSchema"), args)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(str(get(input, "query")))
	c, s := t.context, t.state
	if query == "" || c.Scene.Kind != "group" || c.Mode != "real" {
		return nil, code("runtime_invalid_tool_input")
	}
	user := str(get(input, "userId"))
	limit := int(get(input, "limit").(float64))

	history := r.trimPublished(s).history

	items := make([]any, 0, limit)
	for block := history; block != nil && len(items) < limit; block = block.previous {
		for i := len(block.records) - 1; i >= 0 && len(items) < limit; i-- {
			record := block.records[i]
			m := record.body
			if record.retention.discarded.Load() || get(m, "sceneId") != c.Scene.ID || get(m, "status") != "available" || user != "" && get(m, "senderId") != user {
				continue
			}
			if !matchesMessageText(m, query) {
				continue
			}
			id := idOf(m)
			recalled, err := r.recalled(s, id)
			if err != nil {
				return nil, err
			}
			if recalled {
				continue
			}
			row := r.normalize(m, c.Scene)
			_ = row.Set("origin", "history")
			items = append(items, row)
			c.AddDependency(id)
		}
	}
	if valid, err := r.eligible(c); err != nil {
		return nil, err
	} else if !valid {
		return obj("items", []any{}, "coverage", "unavailable", "reason", "context_cancelled"), nil
	}
	slices.Reverse(items)
	return obj("items", items, "coverage", "partial", "reason", "retained_keyword_matches"), nil
}

func matchesMessageText(m *Object, query string) bool {
	for _, part := range array(get(m, "parts")) {
		if get(part, "type") == "text" && strings.Contains(str(get(part, "text")), query) {
			return true
		}
	}
	return false
}
