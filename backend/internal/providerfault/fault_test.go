package providerfault

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStructuredFactsNeverPublishUnknownFields(t *testing.T) {
	const key = "sk-private-control"
	const chat = "verbatim private message"
	projector := Projector{Credential: key, Request: map[string]any{"input": chat}}
	for _, bad := range []string{
		`{"error":{"code":"` + key + `","type":"` + chat + `","param":"messages[0].` + key + `","message":"` + chat + `"}}`,
		`{"error":{"code":"invalid_request_error","param":"input[2].content[0].text","message":"Unsupported parameter: '` + key + `'. ` + chat + `"}}`,
		strings.Repeat(" ", 16<<10) + `{"error":{"code":"server_error"}}`,
		"<html>Authorization: Bearer " + key + "</html>",
	} {
		got := projector.Read(strings.NewReader(bad))
		b, _ := json.Marshal(got)
		if strings.Contains(string(b), key) || strings.Contains(string(b), chat) {
			t.Fatalf("unsafe %s", b)
		}
	}
	d := projector.Read(strings.NewReader(`{"error":{"type":"invalid_request_error","param":"input[2].content[0].text","message":"Unsupported parameter: 'temperature'."}}`))
	if d.Param != "input[2].content[0].text" || d.Type != "invalid_request_error" || !strings.Contains(d.Message, "parameter") {
		t.Fatal(d)
	}
	for _, raw := range []string{"request-" + key, "req_8f5ce087f62642d389bfdea5047c2754\nInjected: true", "https://name:password@example.invalid", strings.Repeat("a", 32)} {
		if value := RequestID(raw, strings.Repeat("a", 32)); value != "" {
			t.Fatalf("unsafe id %q", value)
		}
	}
	if d := projector.Read(strings.NewReader(`{"response":{"incomplete_details":{"reason":"max_output_tokens"}}}`)); d.Code != "max_output_tokens" {
		t.Fatal(d)
	}
}

func TestProjectMessage(t *testing.T) {
	const credential = "not-a-standard-key"
	const prompt = "whole private user sentence"
	p := Projector{Credential: credential, Request: map[string]any{"messages": []map[string]any{{"role": "user", "content": prompt}}}}
	for _, tc := range []struct {
		name, body, want string
		forbid           []string
	}{
		{"known-wire-fields", `{"error":{"message":"Invalid type for 'input[0].content': expected 'input_text', got 'audio'."}}`, "Invalid type for 'input[0].content': expected 'input_text', got 'audio'.", nil},
		{"vendor-custom", `{"message":"Upstream account pool is warming up; retry after 30s"}`, "Upstream account pool is warming up; retry after 30s", nil},
		{"chinese", `{"detail":{"error":"账户池正在初始化，请在 30 秒后重试"}}`, "账户池正在初始化，请在 30 秒后重试", nil},
		{"json-string-wrapper", `{"error":{"message":"{\"error\":{\"message\":\"JSON syntax: expected a colon at byte 52\"}}"}}`, "JSON syntax: expected a colon at byte 52", nil},
		{"plain-text", "Model gateway timed out after 30 seconds.\n", "Model gateway timed out after 30 seconds.", nil},
		{"label-secrets", `{"message":"Account pool blocked; token=arbitraryToken; secret=arbitrarySecret; credential=arbitraryCredential; retry later."}`, "retry later.", []string{"arbitraryToken", "arbitrarySecret", "arbitraryCredential"}},
		{"url-and-key", `{"message":"Connection rejected: https://user:password@gateway.local/path?token=abcdef. Sent ` + credential + `; check ACL."}`, "check ACL.", []string{"gateway.local", credential, "abcdef", "password"}},
		{"known-and-unknown-key", `{"message":"Authentication denied: sk-demoPrivateKey12345 and ` + credential + `; create a new key."}`, "create a new key.", []string{"sk-demoPrivateKey12345", credential}},
		{"prompt-unmarked", `{"message":"Unsupported parameter 'input'; ` + prompt + `; only text is allowed."}`, "only text is allowed.", []string{prompt}},
		{"prompt-marked", `{"message":"Input exceeds model limit; original input: a transformed private prompt"}`, "Input exceeds model limit", []string{"transformed private prompt"}},
		{"json-tail", `{"message":"Invalid JSON at byte 37; {\"messages\":[{\"content\":\"personal text\"}]}"}`, "Invalid JSON at byte 37", []string{"personal text"}},
		{"not-original-request", `{"detail":[{"msg":"Invalid JSON at byte 12","input":"private in non-message field"}]}`, "Invalid JSON at byte 12", []string{"private in non-message field"}},
		{"no-log-line-injection", `{"error":{"message":"\u001b[31mJSON parse failed\u001b[0m.\r\nTry a valid object.\u202e"}}`, "JSON parse failed. Try a valid object.", []string{"\x1b", "\r", "\n", "\u202e"}},
		{"quoted-chinese", `{"error":{"message":"输入格式不支持「真实请求内容」；请用 'input_text'。"}}`, "请用 'input_text'。", []string{"真实请求内容"}},
		{"cookie-header", `{"message":"Request unauthorized. Cookie: token=oneCredential; stash=twoCredential"}`, "Request unauthorized.", []string{"oneCredential", "twoCredential"}},
		{"error-array", `{"errors":[{"message":"Selected region currently has no deployment"}]}`, "Selected region currently has no deployment", nil},
		{"html", "<!doctype html><script>private-document</script>", "", []string{"private-document"}},
		{"oversized", `{"message":"` + strings.Repeat("private source text ", 240) + `"}`, "", []string{"private source text"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := p.Read(strings.NewReader(tc.body))
			if (tc.want == "" && d.UpstreamMessage != "") || (tc.want != "" && !strings.Contains(d.UpstreamMessage, tc.want)) {
				t.Fatalf("real message %q did not match %q: %+v", d.UpstreamMessage, tc.want, d)
			}
			for _, leak := range tc.forbid {
				if strings.Contains(d.UpstreamMessage+d.Message, leak) {
					t.Fatalf("retained %q in %+v", leak, d)
				}
			}
		})
	}
	decorated := p.message(strings.Repeat("错误。", 130))
	if !utf8.ValidString(decorated) || len(decorated) > messageLogLimit || !strings.HasSuffix(decorated, "…") {
		t.Fatalf("invalid UTF-8 or missing length bound: %q", decorated)
	}
}
