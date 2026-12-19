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
	projector := Projector{Credential: key}
	for _, bad := range []string{
		`{"error":{"code":"` + key + `","type":"` + chat + `","param":"messages[0].` + key + `","input":"` + chat + `"}}`,
		`{"error":{"code":"invalid_request_error","param":"input[2].content[0].text","message":"Unsupported parameter: '` + key + `'. Request body: {\"input\":\"` + chat + `\"}"}}`,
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
	p := Projector{Credential: credential}
	for _, tc := range []struct {
		name, body, want string
		forbid           []string
	}{
		{"known-wire-fields", `{"error":{"message":"Invalid type for 'input[0].content': expected 'input_text', got 'audio'."}}`, "Invalid type for 'input[0].content': expected 'input_text', got 'audio'.", nil},
		{"vendor-custom", `{"message":"Upstream account pool is warming up; retry after 30s"}`, "Upstream account pool is warming up; retry after 30s", nil},
		{"chinese", `{"detail":{"error":"账户池正在初始化，请在 30 秒后重试"}}`, "账户池正在初始化，请在 30 秒后重试", nil},
		{"json-string-wrapper", `{"error":{"message":"{\"error\":{\"message\":\"JSON syntax: expected a colon at byte 52\"}}"}}`, "JSON syntax: expected a colon at byte 52", nil},
		{"plain-text", "Model gateway timed out after 30 seconds.\n", "Model gateway timed out after 30 seconds.", nil},
		{"label-secrets", `{"message":"Account pool blocked; access_token=arbitraryToken; secret=arbitrarySecret; credential=arbitraryCredential; retry later."}`, "retry later.", []string{"arbitraryToken", "arbitrarySecret", "arbitraryCredential"}},
		{"url-and-key", `{"message":"Connection rejected: https://user:password@gateway.local/path?token=abcdef. Sent ` + credential + `; check ACL."}`, "check ACL.", []string{"gateway.local", credential, "abcdef", "password"}},
		{"known-and-unknown-key", `{"message":"Authentication denied: sk-demoPrivateKey12345 and ` + credential + `; create a new key."}`, "create a new key.", []string{"sk-demoPrivateKey12345", credential}},
		{"tool-choice-verbatim", `{"error":{"code":"upstream_error","message":"tool_choice: web_search 'function' and 'required' are not supported for this model."}}`, "tool_choice: web_search 'function' and 'required' are not supported for this model.", nil},
		{"quoted-custom", `{"message":"Unsupported value 'custom-policy-a11' for tool_choice. Valid options: [\"auto\",\"none\",\"required\"]"}`, `Unsupported value 'custom-policy-a11' for tool_choice. Valid options: ["auto","none","required"]`, nil},
		{"long-option", `{"message":"Unsupported named parameter experimental_activation_strategy_flags_alpha3"}`, "experimental_activation_strategy_flags_alpha3", nil},
		{"json-example", `{"message":"Expected request body: {\"count\":17}."}`, `Expected request body: {"count":17}.`, nil},
		{"reply-diagnostic", `{"message":"Input exceeds model limit; input: wav_hq_v3"}`, "Input exceeds model limit; input: wav_hq_v3", nil},
		{"URL-malformed-auth-query", `{"message":"Too many requests; visit https://gateway.local:invalid/v1?t%6fken=queryCredential;region=limited for details"}`, "for details", []string{"queryCredential"}},
		{"URL-malformed-userinfo", `{"message":"Check https://test-user:secret-password@gateway.local:invalid/v1 before retrying"}`, "before retrying", []string{"secret-password"}},
		{"ordinary-link", `{"message":"API key is invalid. See https://example.com/docs/models?type=function#tool-choice"}`, "API key is invalid. See https://example.com/docs/models?type=function#tool-choice", nil},
		{"json-tail", `{"message":"Invalid JSON at byte 37; original request: {\"messages\":[{\"content\":\"personal text\"}]}"}`, "Invalid JSON at byte 37", []string{"personal text"}},
		{"json-request-no-label", `{"message":"Bad request: {\"model\":\"model-fixture\",\"input\":\"personal text\"}"}`, "Bad request: [request body omitted]", []string{"personal text"}},
		{"raw-json", `{"model":"test","input":"private unstructured request"}`, "", []string{"private unstructured request"}},
		{"malformed-raw-json", `{"broken":"private unstructured request"`, "", []string{"private unstructured request"}},
		{"not-original-request", `{"detail":[{"msg":"Invalid JSON at byte 12","input":"private in non-message field"}]}`, "Invalid JSON at byte 12", []string{"private in non-message field"}},
		{"no-log-line-injection", `{"error":{"message":"\u001b[31mJSON parse failed\u001b[0m.\r\nTry a valid object.\u202e"}}`, "JSON parse failed. Try a valid object.", []string{"\x1b", "\r", "\n", "\u202e"}},
		{"quoted-chinese", `{"error":{"message":"输入格式不支持「真实请求内容」；请用 'input_text'。"}}`, "「真实请求内容」；请用 'input_text'。", nil},
		{"cookie-header", `{"message":"Request unauthorized. Cookie: token=oneCredential; stash=twoCredential"}`, "Request unauthorized.", []string{"oneCredential", "twoCredential"}},
		{"error-array", `{"errors":[{"message":"Selected region currently has no deployment"}]}`, "Selected region currently has no deployment", nil},
		{"html", "<!doctype html><script>private-document</script>", "", []string{"private-document"}},
		{"oversized", `{"message":"` + strings.Repeat("private source text ", 950) + `"}`, "", []string{"private source text"}},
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
	long := strings.Repeat("an upstream explanation. ", 100) + "tool_choice: type 'tool' and 'any' are not supported for this model."
	if got := p.message(long); got != long {
		t.Fatalf("message below the limit was changed: %q", got)
	}
	if got := p.message(`Invalid request; request body: {"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("private message fragment ", 1000)); !strings.Contains(got, "Invalid request; request body: [request body omitted]") || strings.Contains(got, "private message fragment") {
		t.Fatalf("incomplete request echo leaked: %q", got)
	}
	if got := p.message(`Provider rejected example {"choice": [`); got != `Provider rejected example {"choice": [` {
		t.Fatalf("ordinary incomplete JSON example was changed: %q", got)
	}
	decorated := p.message(strings.Repeat("错误。", 2500))
	if !utf8.ValidString(decorated) || len(decorated) > messageLogLimit || !strings.HasSuffix(decorated, "… [truncated]") {
		t.Fatalf("invalid UTF-8 or missing length bound: %q", decorated)
	}
}
