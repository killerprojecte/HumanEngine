package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
)

func serveMixedLoadModel(w http.ResponseWriter, r *http.Request, entered chan<- struct{}, release <-chan struct{}, decisions, plans, sends *atomic.Int32) error {
	return serveMixedLoadModelTo(w, r, entered, release, decisions, plans, sends, "")
}

func serveMixedLoadModelTo(w http.ResponseWriter, r *http.Request, entered chan<- struct{}, release <-chan struct{}, decisions, plans, sends *atomic.Int32, targetText string) error {
	var req struct {
		Model    string
		Messages []struct{ Role, Content string }
		Tools    []struct{ Function struct{ Name string } }
	}
	if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "mixed-load" {
		return fmt.Errorf("unexpected fixture provider wire")
	}
	data := map[string]json.RawMessage{}
	hasTool := false
	for _, m := range req.Messages {
		if m.Role == "tool" {
			hasTool = true
		}
		if m.Role == "user" {
			_ = json.Unmarshal([]byte(m.Content), &data)
		}
	}
	names := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		names = append(names, tool.Function.Name)
	}
	var name string
	var args any
	switch {
	case slices.Contains(names, "participation__decide"):
		name = "participation__decide"
		if decisions.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return r.Context().Err()
		}
		var rows []struct {
			ID    string
			Parts []struct{ Text string }
		}
		if json.Unmarshal(data["messages"], &rows) != nil || len(rows) == 0 {
			return fmt.Errorf("missing participation targets")
		}
		selected := rows[0].ID
		if targetText != "" {
			selected = ""
			for _, row := range rows {
				if slices.ContainsFunc(row.Parts, func(part struct{ Text string }) bool { return part.Text == targetText }) {
					selected = row.ID
					break
				}
			}
			if selected == "" {
				return fmt.Errorf("missing expected participation target")
			}
		}
		args = map[string]any{"action": "reply", "reasonCode": "fixture", "targetMessageIds": []string{selected}}
	case slices.Contains(names, "reply__plan"):
		name = "reply__plan"
		plans.Add(1)
		var contract map[string]json.RawMessage
		if json.Unmarshal(data["planContract"], &contract) != nil {
			return fmt.Errorf("missing plan contract")
		}
		args = map[string]any{"action": "reply", "deliveryTool": "messages.send", "targetMessageIds": contract["targetMessageIds"], "contextMessageIds": contract["contextMessageIds"], "strategy": "Answer the synthetic request.", "constraints": []any{}, "facts": []any{}, "assets": []any{}, "emoji": []any{}, "actions": []any{}}
	case slices.Contains(names, "messages__send") && !hasTool:
		name = "messages__send"
		sends.Add(1)
		args = map[string]any{"operationId": "mixed-load-send", "segments": []any{map[string]any{"parts": []any{map[string]any{"type": "text", "text": "Synthetic mixed-load reply."}}}}}
		if targetText != "" {
			var plan struct{ TargetMessageIDs []string }
			if json.Unmarshal(data["plan"], &plan) != nil || len(plan.TargetMessageIDs) != 1 {
				return fmt.Errorf("missing expected delivery target")
			}
			args.(map[string]any)["segments"].([]any)[0].(map[string]any)["replyToId"] = plan.TargetMessageIDs[0]
		}
	default:
		return fmt.Errorf("unexpected fixture model stage")
	}
	message := map[string]any{"role": "assistant", "content": ""}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	message["tool_calls"] = []any{map[string]any{"id": "mixed-" + name, "type": "function", "function": map[string]string{"name": name, "arguments": string(raw)}}}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": message, "finish_reason": "tool_calls"}}, "usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6}})
}
