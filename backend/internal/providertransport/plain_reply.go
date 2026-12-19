package providertransport

import "strings"

// Only call after ParseResponses accepted the complete terminal response.
// The transport transcript may also contain commentary or reasoning; neither
// is a message to send to the conversation.
func finalAssistantText(output []any) string {
	var parts []string
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		if item["type"] != "message" || (item["role"] != nil && item["role"] != "assistant") || (item["phase"] != nil && item["phase"] != "final_answer") {
			continue
		}
		content, _ := item["content"].([]any)
		for _, raw := range content {
			part, _ := raw.(map[string]any)
			if text, ok := part["text"].(string); part["type"] == "output_text" && ok {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
