package providerfault

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Projector is scoped to a single provider request. Request and Credential are
// only used to remove echoed bytes. They must never be put into a Detail.
type Projector struct {
	Credential string
	Request    map[string]any
}

const (
	messageInputLimit = 4096
	credentialRemoved = "\ufdd0"
	contentRemoved    = "\ufdd1"
	messageLogLimit   = 320 // bytes, cut only at UTF-8 rune boundaries
)

var (
	ansiEscape = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	// Keep diagnostic width without keeping any URL components, including
	// credentials in the path, query, or a userinfo section.
	errorURL        = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]{1,15}://|\bwww\.|//[^\s"'<>]+[@?]|\b(?:[a-z0-9-]+\.)+[a-z]{2,}(?::[0-9]+)?[/\?])[^\s"'<>]*|\bdata:[^\s"'<>]+`)
	credentialLabel = regexp.MustCompile(`(?i)\b((?:(?:x[-_ ]?)?api[-_ ]?key|access[-_ ]?token|refresh[-_ ]?token|client[-_ ]?secret|secret[-_ ]?key|private[-_ ]?key|password|passwd|authorization|cookie|set-cookie|token|secret|credential|session(?:[-_ ]?(?:id|token))?|csrf[-_ ]?token|api[-_ ]?token|x[-_ ]?auth[-_ ]?token)\b(?:[ "'\x60]*(?:provided)?\s*[:=]\s*|\s+(?:is|was)\s+))(?:"[^"]*"|'[^']*'|\x60[^\x60]*\x60|(?:(?:Bearer|Basic)\s+)?[^\s,;]+)`)
	cookieHeader    = regexp.MustCompile(`(?i)\b((?:set-)?cookie\s*[:=]\s*).*?$`)
	credentialToken = regexp.MustCompile(`(?i)\b(?:bearer\s+[A-Za-z0-9._~+/-]+=*|(?:sk-(?:(?:proj|svcacct|ant-api03)-)?|github_pat_|gh[pousr]_|xox[baprs]-|ya29\.|aiza|eyj)[A-Za-z0-9._~+/-]{5,}=*|(?:akia|asia)[a-z0-9]{16})`)
	emailAddress    = regexp.MustCompile(`(?i)\b[a-z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-z0-9.-]+\.[a-z]{2,}\b`)
	opaqueToken     = regexp.MustCompile(`[A-Za-z0-9+/=_-]{32,}`)
	// These introduce data, not a diagnostic. A useful clause before the echo
	// can be retained even if the provider did not delimit or escape the value.
	echoMarker  = regexp.MustCompile(`(?i)(?:^|[\s;,(\[])((?:(?:raw|original|full|submitted|received|provided|echoed)\s+)(?:prompt|input|messages|request|value|body|content|payload)|(?:prompt|request body|request payload|request content|request JSON|request data|response body|payload|tool arguments|private (?:reply|message)|user content|chat history|system instructions|echo)|(?:request|input) was)\s*['"]?\s*(?::|=|\bis\b)\s*|(?:^|[\s;,(\[，；])(?:原始(?:请求|输入)|请求体|请求内容|输入内容|提示词|工具参数)\s*[:：=]\s*`)
	jsonEcho    = regexp.MustCompile(`[\{\[]\s*(?:["{\[]|\x60)`)
	quotedValue = regexp.MustCompile(`"[^"]*"|\x60[^\x60]*\x60|(?:^|[\s(=:])'[^']*'|“[^”]*”|‘[^’]*’|「[^」]*」|『[^』]*』`)
)

func (p Projector) message(raw string) string {
	if raw == "" || len(raw) > messageInputLimit || !utf8.ValidString(raw) {
		return ""
	}
	s := singleLine(ansiEscape.ReplaceAllString(strings.NewReplacer(credentialRemoved, "", contentRemoved, "").Replace(raw), ""))
	if s == "" || strings.HasPrefix(s, "<") || strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[{") {
		return ""
	}
	// Compare with the actual request before rewriting its values. Never add
	// anything from that request to the eventual log.
	s = p.removeRequestEcho(s)
	if s == "" {
		return ""
	}
	if i := echoMarker.FindStringIndex(s); i != nil {
		s = strings.TrimRight(s[:i[0]], " :,;(-")
	}
	if i := jsonEcho.FindStringIndex(s); i != nil {
		s = strings.TrimRight(s[:i[0]], " :,;(-")
	}
	s = errorURL.ReplaceAllString(s, "[URL omitted]")
	s = cookieHeader.ReplaceAllString(s, "${1}"+credentialRemoved)
	s = credentialLabel.ReplaceAllString(s, "${1}"+credentialRemoved)
	s = credentialToken.ReplaceAllString(s, credentialRemoved)
	s = emailAddress.ReplaceAllString(s, "[address omitted]")
	s = opaqueToken.ReplaceAllString(s, "[value omitted]")
	s = quotedValue.ReplaceAllStringFunc(s, func(part string) string {
		q := strings.TrimLeftFunc(part, func(r rune) bool { return unicode.IsSpace(r) || r == '(' || r == '=' || r == ':' })
		if len(q) < 2 {
			return part
		}
		_, opening := utf8.DecodeRuneInString(q)
		_, closing := utf8.DecodeLastRuneInString(q)
		if len(q) < opening+closing {
			return part
		}
		inner := q[opening : len(q)-closing]
		if fieldPath.MatchString(inner) || enum(strings.ToLower(inner), "array", "object", "string", "integer", "number", "boolean", "null", "json", "required", "auto", "none", "audio", "image", "text", "input_audio", "input_image", "input_text", "output_audio", "output_text") != "" {
			return part
		}
		return part[:len(part)-len(q)] + "[value omitted]"
	})
	s = strings.TrimSpace(strings.NewReplacer(credentialRemoved, "[credential omitted]", contentRemoved, "[request content omitted]").Replace(s))
	if len(s) > messageLogLimit {
		end := messageLogLimit - len("…")
		for !utf8.RuneStart(s[end]) {
			end--
		}
		s = strings.TrimSpace(s[:end]) + "…"
	}
	return s
}

func singleLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
}

func (p Projector) removeRequestEcho(s string) string {
	if p.Credential != "" {
		s = strings.ReplaceAll(s, p.Credential, credentialRemoved)
		if clean := singleLine(p.Credential); clean != "" && clean != p.Credential {
			s = strings.ReplaceAll(s, clean, credentialRemoved)
		}
	}
	// Only inspect the request on failures. Bound how much we inspect, even
	// on huge context windows or large inline image batches.
	left := 4096
	byteBudget := 256 << 10
	var visit func(any, int)
	visit = func(value any, depth int) {
		if left <= 0 || byteBudget <= 0 || depth >= 16 || s == "" {
			return
		}
		left--
		switch v := value.(type) {
		case map[string]any:
			for k, child := range v {
				// Wire discriminator values are not user content.
				if k != "role" && k != "type" {
					visit(child, depth+1)
				}
				if left <= 0 || byteBudget <= 0 || s == "" {
					return
				}
			}
		case []any:
			for _, child := range v {
				visit(child, depth+1)
				if left <= 0 || byteBudget <= 0 || s == "" {
					return
				}
			}
		case []map[string]any:
			for _, child := range v {
				visit(child, depth+1)
				if left <= 0 || byteBudget <= 0 || s == "" {
					return
				}
			}
		case []string:
			for _, child := range v {
				visit(child, depth+1)
				if left <= 0 || byteBudget <= 0 || s == "" {
					return
				}
			}
		case string:
			if len(v) > messageInputLimit {
				// Keep inspecting bounded if a gateway echoes a large input
				// prefix/suffix, including inline images.
				head, tail := v[:messageInputLimit], v[len(v)-messageInputLimit:]
				byteBudget -= len(head) + len(tail)
				if strings.Contains(head, s) || strings.Contains(tail, s) {
					s = ""
				}
				return
			}
			byteBudget -= len(v)
			v = strings.TrimSpace(v)
			if len(v) < 4 {
				if s == v && v != "" {
					s = ""
				}
				return
			}
			if needle := singleLine(v); needle != "" {
				s = strings.ReplaceAll(s, needle, contentRemoved)
			}
		}
	}
	for _, key := range []string{"messages", "input", "instructions", "prompt", "tools", "metadata", "user", "previous_response_id", "prompt_cache_key"} {
		visit(p.Request[key], 0)
	}
	return s
}
