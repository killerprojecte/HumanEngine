package providerfault

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStructuredFactsNeverPublishUnknownFields(t *testing.T) {
	const key = "sk-private-control"
	const chat = "verbatim private message"
	for _, bad := range []string{
		`{"error":{"code":"` + key + `","type":"` + chat + `","param":"messages[0].` + key + `","message":"` + chat + `"}}`,
		`{"error":{"code":"invalid_request_error","param":"input[2].content[0].text","message":"Unsupported parameter: '` + key + `'. ` + chat + `"}}`,
		strings.Repeat(" ", 16<<10) + `{"error":{"code":"server_error"}}`,
		"<html>Authorization: Bearer " + key + "</html>",
	} {
		got := Read(strings.NewReader(bad))
		b, _ := json.Marshal(got)
		if strings.Contains(string(b), key) || strings.Contains(string(b), chat) {
			t.Fatalf("unsafe %s", b)
		}
	}
	d := Read(strings.NewReader(`{"error":{"type":"invalid_request_error","param":"input[2].content[0].text","message":"Unsupported parameter: 'temperature'."}}`))
	if d.Param != "input[2].content[0].text" || d.Type != "invalid_request_error" || !strings.Contains(d.Message, "parameter") {
		t.Fatal(d)
	}
	for _, raw := range []string{"request-" + key, "req_8f5ce087f62642d389bfdea5047c2754\nInjected: true", "https://name:password@example.invalid", strings.Repeat("a", 32)} {
		if value := RequestID(raw, strings.Repeat("a", 32)); value != "" {
			t.Fatalf("unsafe id %q", value)
		}
	}
	if d := Read(strings.NewReader(`{"response":{"incomplete_details":{"reason":"max_output_tokens"}}}`)); d.Code != "max_output_tokens" {
		t.Fatal(d)
	}
}
