package providerwire

import "sort"

// strictSendSchema adapts the core send schema to the Responses structured
// output subset without changing the runtime schema or other tools.
func strictSendSchema(src Object) (Object, error) {
	out := clone(src)
	delete(out, "$schema")
	if choices, ok := src["oneOf"]; ok {
		variants, err := arr(choices)
		if err != nil || len(variants) == 0 {
			return nil, fail("invalid_replyer_send_schema")
		}
		adapted := make([]any, 0, len(variants))
		for _, variant := range variants {
			node, err := obj(variant)
			if err != nil {
				return nil, err
			}
			wire, err := strictSendSchema(node)
			if err != nil {
				return nil, err
			}
			adapted = append(adapted, wire)
		}
		delete(out, "oneOf")
		out["anyOf"] = adapted // the part type keeps these variants disjoint
	}
	if value, ok := src["const"]; ok {
		delete(out, "const")
		out["enum"] = []any{value}
	}
	switch src["type"] {
	case "object":
		props, err := obj(src["properties"])
		if err != nil {
			return nil, err
		}
		required, err := arr(src["required"])
		if err != nil {
			return nil, err
		}
		wasRequired := map[string]bool{}
		for _, field := range required {
			name, err := str(field)
			if err != nil {
				return nil, err
			}
			wasRequired[name] = true
		}
		properties := Object{}
		names := make([]string, 0, len(props))
		for name, value := range props {
			node, err := obj(value)
			if err != nil {
				return nil, err
			}
			wire, err := strictSendSchema(node)
			if err != nil {
				return nil, err
			}
			if !wasRequired[name] {
				if name != "replyToId" || wire["type"] != "string" {
					return nil, fail("invalid_replyer_send_schema")
				}
				wire["type"] = []any{"string", "null"}
				wire["description"] = "Use a planned target message ID to quote it, or null to send without quoting."
			}
			names = append(names, name)
			properties[name] = wire
		}
		sort.Strings(names)
		out["properties"] = properties
		out["required"] = names
		out["additionalProperties"] = false
	case "array":
		node, err := obj(src["items"])
		if err != nil {
			return nil, err
		}
		wire, err := strictSendSchema(node)
		if err != nil {
			return nil, err
		}
		out["items"] = wire
	}
	return out, nil
}
