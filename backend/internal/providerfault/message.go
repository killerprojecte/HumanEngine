package providerfault

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Projector knows the credential for this request, not its inputs or tools.
type Projector struct{ Credential string }

const (
	messageInputLimit = 16 << 10
	messageLogLimit   = 8 << 10 // bytes, cut only at UTF-8 rune boundaries
	credentialRemoved = "[credential omitted]"
)

var (
	ansiEscape      = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	htmlDocument    = regexp.MustCompile(`(?i)^<(?:!doctype\b|html\b|head\b|body\b|script\b|div\b)`)
	errorURL        = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]{1,15}://|//[^\s"'<>]+@)[^\s"'<>]+`)
	credentialLabel = regexp.MustCompile(`(?i)\b((?:(?:(?:x[-_ ]?)?api[-_ ]?(?:key|token)|access[-_ ]?token|refresh[-_ ]?token|client[-_ ]?secret|secret[-_ ]?key|private[-_ ]?key|password|passwd|authorization|x[-_ ]?auth[-_ ]?token|csrf[-_ ]?token|session[-_ ]?(?:id|token))\b(?:[ "'\x60]*(?:provided)?\s*[:=]\s*)|(?:secret|credential)\s*=\s*))(?:"[^"]*"|'[^']*'|\x60[^\x60]*\x60|(?:(?:Bearer|Basic)\s+)?[^\s,;]+)`)
	cookieHeader    = regexp.MustCompile(`(?i)\b((?:set-)?cookie\s*[:=]\s*).*$`)
	credentialToken = regexp.MustCompile(`(?i)\b(?:bearer\s+[A-Za-z0-9._~+/-]+=*|(?:sk-(?:(?:proj|svcacct|ant-api03)-)?|github_pat_|gh[pousr]_|xox[baprs]-|ya29\.|aiza|eyj)[A-Za-z0-9._~+/-]{5,}=*|(?:akia|asia)[a-z0-9]{16})`)
	requestSkeleton = regexp.MustCompile(`^(?:\{\s*"(?:model|messages|input|prompt|instructions|tools)"|\[\s*\{\s*"(?:role|content)")\s*:`)
	requestMarker   = regexp.MustCompile(`(?i)(?:\b(?:(?:raw|original|echoed|submitted) request(?: body| payload)?|request (?:body|payload))\s*[:=]\s*|(?:请求体|原始请求)\s*[:：=]\s*)$`)
)

func (p Projector) message(raw string) string {
	if raw == "" {
		return ""
	}
	cropped := len(raw) > messageInputLimit
	if cropped {
		// Leave room beyond the stored prefix to identify whole credential
		// tokens before truncating. Repair the transport cutoff's final rune.
		end := messageInputLimit
		for !utf8.RuneStart(raw[end]) {
			end--
		}
		if p.Credential != "" && len(p.Credential) > messageInputLimit-messageLogLimit {
			if i := strings.Index(raw[:min(len(raw), end+len(p.Credential))], p.Credential); i >= 0 && i < end && i+len(p.Credential) > end {
				end = i
			}
		}
		raw = raw[:end]
	}
	if !utf8.ValidString(raw) {
		return ""
	}
	s := singleLine(ansiEscape.ReplaceAllString(raw, ""))
	if s == "" || htmlDocument.MatchString(s) {
		return ""
	}
	// Preserve protocol names, literal values, quotes and examples. Omit only
	// an actual request dump, not individual words from the submitted request.
	s = omitRequestDump(s)
	s = errorURL.ReplaceAllStringFunc(s, omitCredentialURL)
	if p.Credential != "" {
		// Use a temporary placeholder so a surrounding Authorization label
		// does not match just the first word of the replacement.
		s = strings.ReplaceAll(s, p.Credential, "\ufdd0")
		if clean := singleLine(p.Credential); clean != "" && clean != p.Credential {
			s = strings.ReplaceAll(s, clean, "\ufdd0")
		}
	}
	s = cookieHeader.ReplaceAllString(s, "${1}\ufdd0")
	s = credentialLabel.ReplaceAllString(s, "${1}\ufdd0")
	s = credentialToken.ReplaceAllString(s, "\ufdd0")
	s = strings.ReplaceAll(s, "\ufdd0", credentialRemoved)
	const suffix = " … [truncated]"
	if cropped || len(s) > messageLogLimit {
		end := min(len(s), messageLogLimit-len(suffix))
		for end < len(s) && !utf8.RuneStart(s[end]) {
			end--
		}
		s = strings.TrimSpace(s[:end]) + suffix
	}
	return s
}

func singleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	separating := false
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Cf, r) || r == '\ufdd0':
			// No hidden bidi/formatting or reserved redaction marker.
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			if !separating {
				b.WriteByte(' ')
				separating = true
			}
		default:
			b.WriteRune(r)
			separating = false
		}
	}
	return strings.TrimSpace(b.String())
}

func omitCredentialURL(s string) string {
	// Even a malformed URL may contain real userinfo or signed query
	// values. Do not let a URL parser error bypass those obvious markers.
	authority := strings.TrimPrefix(s, "//")
	if _, after, ok := strings.Cut(s, "://"); ok {
		authority = after
	}
	if end := strings.IndexAny(authority, "/?#"); end != -1 {
		authority = authority[:end]
	}
	if strings.Contains(authority, "@") {
		return "[credential URL omitted]"
	}
	_, query, _ := strings.Cut(s, "?")
	query, _, _ = strings.Cut(query, "#")
	for _, field := range strings.FieldsFunc(query, func(r rune) bool { return r == '&' || r == ';' }) {
		k, _, assigned := strings.Cut(field, "=")
		if !assigned {
			continue
		}
		if name, err := url.QueryUnescape(k); err == nil {
			k = name
		}
		switch strings.ToLower(k) {
		case "key", "api_key", "apikey", "access_token", "refresh_token", "token", "password", "client_secret", "authorization", "sig", "signature", "x-amz-credential", "x-amz-signature":
			return "[credential URL omitted]"
		}
	}
	return s
}

func omitRequestDump(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		labelled := requestMarker.MatchString(s[max(0, i-96):i])
		if !labelled && s[i] != '{' {
			continue
		}
		d := json.NewDecoder(strings.NewReader(s[i:]))
		var value json.RawMessage
		if d.Decode(&value) != nil {
			// A provider can truncate an echoed body before its JSON closes,
			// including at our own inspection limit. Omit an unmistakably
			// labelled request skeleton, not arbitrary incomplete examples.
			if labelled && requestSkeleton.MatchString(s[i:]) {
				return s[:i] + "[request body omitted]"
			}
			continue
		}
		if s[i] == '{' {
			var object map[string]json.RawMessage
			if json.Unmarshal(value, &object) != nil || (!labelled && object["model"] == nil) ||
				(object["messages"] == nil && object["input"] == nil && object["prompt"] == nil && object["instructions"] == nil) {
				continue
			}
		} else {
			// A request update can be just a role/content array. Lists of
			// scalar values (e.g. valid tool_choice values) are not dumps.
			var messages []map[string]json.RawMessage
			if json.Unmarshal(value, &messages) != nil || len(messages) == 0 ||
				(messages[0]["content"] == nil && messages[0]["role"] == nil) {
				continue
			}
		}
		end := i + int(d.InputOffset())
		s = s[:i] + "[request body omitted]" + s[end:]
		i += len("[request body omitted]") - 1
	}
	return s
}
