// Package providerfault projects an untrusted upstream error into log-only facts.
// Error strings can echo whole prompts, credentials or provider response bodies.
package providerfault

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
)

type Detail struct {
	Code            string
	Type            string
	Param           string
	Message         string
	UpstreamMessage string
	RequestID       string
}

// Read only complete small error envelopes. No payload outside recognized
// error slots (or a short plain-text error) is passed to the log projection.
func (p Projector) Read(r io.Reader) Detail {
	const diagnosticLimit = 16 << 10
	b, err := io.ReadAll(io.LimitReader(r, diagnosticLimit+1))
	switch {
	case err != nil:
		return Detail{Message: "Upstream error body could not be read"}
	case len(b) > diagnosticLimit:
		return Detail{Message: "Upstream error envelope exceeds the diagnostics size limit"}
	case len(b) == 0:
		return Detail{Message: "Upstream returned an empty error body"}
	}
	d := p.Payload(b)
	if d == (Detail{}) {
		d.Message = "Upstream JSON has no recognized diagnostic fields"
	}
	return d
}

func (p Projector) safeFact(v string) bool {
	return p.Credential == "" || !strings.Contains(v, p.Credential)
}

// Payload also handles explicit SSE error events whose data is plain text.
func (p Projector) Payload(b []byte) Detail {
	if len(b) > 16<<10 {
		return Detail{Message: "Upstream error envelope exceeds the diagnostics size limit"}
	}
	var raw any
	if json.Unmarshal(b, &raw) == nil {
		switch v := raw.(type) {
		case map[string]any:
			return p.Envelope(v)
		case string:
			return Detail{UpstreamMessage: p.message(v)}
		}
		return Detail{}
	}
	// Do not mistake malformed JSON, a web page or multiple response lines
	// for a plain-text diagnostic. Embedded JSON in a real message field is
	// treated independently by the error-message sanitizer.
	plain := strings.TrimSpace(string(b))
	if plain != "" && !strings.ContainsAny(plain, "\r\n") && !strings.HasPrefix(plain, "[") && !strings.HasPrefix(plain, "{") && !strings.HasPrefix(plain, "<") && !strings.HasPrefix(plain, `"`) {
		if m := p.message(plain); m != "" {
			return Detail{UpstreamMessage: m}
		}
	}
	return Detail{Message: "Upstream returned a non-JSON error body"}
}

var requestID = regexp.MustCompile(`^(?:(?:req[_-])?[0-9a-fA-F]{16,64}|(?:req[_-])?[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})$`)

func RequestID(v, credential string) string {
	if requestID.MatchString(v) && (credential == "" || !strings.Contains(v, credential)) {
		return v
	}
	return ""
}

func value(o map[string]any, key string) string { v, _ := o[key].(string); return v }
func enum(s string, options ...string) string {
	for _, v := range options {
		if s == v {
			return v
		}
	}
	return ""
}

func errorCode(s string) string {
	return enum(s, "invalid_request_error", "invalid_request", "bad_request", "invalid_api_key", "authentication_error", "permission_denied", "permission_error", "invalid_grant", "account_deactivated", "model_not_found", "model_not_available", "unsupported_model", "upstream_error", "upstream_timeout", "model_overloaded", "model_not_supported", "invalid_tool_schema", "no_available_channel", "no_available_account", "invalid_api_key_error", "unauthorized", "not_found_error", "conflict_error", "context_length_exceeded", "max_output_tokens", "content_filter", "content_policy_violation", "safety", "invalid_value", "invalid_type", "invalid_parameter", "unsupported_parameter", "unsupported_value", "missing_required_parameter", "invalid_tool_call", "invalid_tool_arguments", "invalid_function_parameters", "invalid_json_schema", "invalid_prompt", "previous_response_not_found", "rate_limit_exceeded", "rate_limit_error", "insufficient_quota", "billing_hard_limit_reached", "tokens", "requests", "server_error", "internal_error", "internal_server_error", "api_error", "overloaded_error", "service_unavailable", "timeout", "request_timeout", "RESOURCE_EXHAUSTED", "INVALID_ARGUMENT", "PERMISSION_DENIED", "UNAUTHENTICATED", "NOT_FOUND", "UNAVAILABLE", "INTERNAL", "DEADLINE_EXCEEDED")
}

// Only known wire property names and array positions, never tool names, user
// data, URLs, or provider-supplied identifiers.
var fieldPath = regexp.MustCompile(`^(?:model|input|messages|tools|tool_choice|max_tokens|max_completion_tokens|max_output_tokens|temperature|top_p|stream|stream_options|reasoning|reasoning_effort|response_format|previous_response_id|store|include|instructions|parallel_tool_calls|prompt_cache_key|text|dimensions)(?:(?:\[[0-9]{1,5}\])|(?:\.(?:content|role|name|type|input|id|function|parameters|effort|summary|format|strict|schema|tool_call_id|tool_calls|arguments|include_usage|text|image_url))){0,8}$`)
var quotedField = regexp.MustCompile(`(?i)^(?:unsupported parameter|unknown parameter|missing required parameter|invalid value for|unsupported value for)[: ]+['"]([^'"]{1,100})['"]`)

func firstError(v any) map[string]any {
	if list, ok := v.([]any); ok && len(list) > 0 {
		first, _ := list[0].(map[string]any)
		return first
	}
	return nil
}

func directMessage(o map[string]any) string {
	for _, field := range []string{"message", "detail", "error", "msg"} {
		if m := value(o, field); m != "" {
			return m
		}
	}
	return ""
}

func (projector Projector) Envelope(o map[string]any) Detail {
	outer := directMessage(o)
	if resp, ok := o["response"].(map[string]any); ok {
		o = resp
	}
	incomplete := ""
	if v, ok := o["incomplete_details"].(map[string]any); ok {
		incomplete = errorCode(value(v, "reason"))
		if !projector.safeFact(incomplete) {
			incomplete = ""
		}
	}
	// Gateways occasionally wrap error slots one or two layers deep. Do not
	// walk arbitrary objects: input, metadata and output are not diagnostics.
	for i := 0; i < 3; i++ {
		if outer == "" {
			outer = directMessage(o)
		}
		if v, ok := o["error"].(map[string]any); ok {
			o = v
		} else if v, ok := o["detail"].(map[string]any); ok {
			o = v
		} else if v := firstError(o["detail"]); v != nil {
			o = v
		} else if v := firstError(o["errors"]); v != nil {
			o = v
		} else {
			break
		}
	}
	code := errorCode(value(o, "code"))
	if code == "" {
		code = errorCode(value(o, "status"))
	}
	if !projector.safeFact(code) {
		code = ""
	}
	typ := errorCode(value(o, "type"))
	if !projector.safeFact(typ) {
		typ = ""
	}
	if code == "" {
		code = incomplete
	}
	d := Detail{Code: code, Type: typ}
	p := value(o, "param")
	m := directMessage(o)
	if m == "" {
		m = outer
	}
	if m == "" && incomplete != "" {
		d.Message = "Provider reported an incomplete response"
	}
	if len(m) <= messageInputLimit && strings.HasPrefix(strings.TrimSpace(m), "{") {
		var nested map[string]any
		if json.Unmarshal([]byte(m), &nested) == nil {
			if v, ok := nested["error"].(map[string]any); ok {
				nested = v
			}
			if inner := value(nested, "message"); inner != "" {
				m = inner
			}
		}
	}
	if p == "" {
		if matches := quotedField.FindStringSubmatch(m); len(matches) == 2 {
			p = matches[1]
		}
	}
	if fieldPath.MatchString(p) && projector.safeFact(p) {
		d.Param = p
	}
	d.UpstreamMessage = projector.message(m)
	// Classify from the safe projection, not an echoed prompt that contains an
	// error-like phrase. A retained technical reason is still useful when an
	// error carries no exposable message.
	msg := strings.ToLower(d.UpstreamMessage)
	switch {
	case strings.Contains(msg, "maximum context length") || strings.Contains(msg, "context window") || strings.Contains(msg, "context length"):
		d.Message = "Input exceeds the model context limit"
	case strings.HasPrefix(msg, "unsupported parameter") || strings.HasPrefix(msg, "unknown parameter") || strings.Contains(msg, "is not supported with this model"):
		d.Message = "The provider does not support this request parameter"
	case strings.HasPrefix(msg, "missing required parameter"):
		d.Message = "A required request parameter is missing"
	case strings.HasPrefix(msg, "invalid value for") || strings.HasPrefix(msg, "unsupported value"):
		d.Message = "The provider rejected a parameter value"
	case strings.Contains(msg, "tool") && (strings.Contains(msg, "call_id") || strings.Contains(msg, "tool_call_id") || strings.Contains(msg, "tool call id")):
		d.Message = "The provider could not match a tool result to its call"
	case strings.Contains(msg, "no available channel") || strings.Contains(msg, "no available account") || strings.Contains(msg, "no endpoints found"):
		d.Message = "No upstream account or endpoint is available for the model"
	case strings.Contains(msg, "model") && (strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found") || strings.Contains(msg, "do not have access")):
		d.Message = "The provider cannot find or authorize this model"
	case strings.Contains(msg, "invalid schema") || strings.Contains(msg, "schema for function"):
		d.Message = "The provider rejected the tool or response schema"
	case strings.Contains(msg, "quota") || strings.Contains(msg, "credit balance"):
		d.Message = "The provider reports insufficient quota"
	case strings.Contains(msg, "rate limit") || strings.Contains(msg, "too many requests"):
		d.Message = "The provider reports a rate limit"
	case strings.Contains(msg, "api key") || strings.Contains(msg, "authentication"):
		d.Message = "The provider rejected authentication"
	case strings.Contains(msg, "overload") || strings.Contains(msg, "service unavailable"):
		d.Message = "The provider reports that the service is unavailable"
	default:
		if m != "" && d.UpstreamMessage == "" {
			d.Message = "Provider message omitted by diagnostics redaction or size limit"
		}
	}
	return d
}
