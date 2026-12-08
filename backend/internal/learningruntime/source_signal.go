package learningruntime

import (
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
)

type sourceSignal struct {
	plain       string // normalized surrounding whitespace only
	low         bool   // no learning admission
	contextOnly bool   // may support another event, not a durable assertion alone
}

var standaloneLaugh = regexp.MustCompile(`^(?:哈{2,}|呵{2,}|嘿{2,}|嘻{2,}|[wｗ]{3,}|(?:ha){2,}|(?:he){2,}|l(?:o)+l|lmao+|rofl)$`)

// Signal admission is narrower than content moderation: a quote, structured
// mention or non-text part may turn even one character into useful evidence.
func classifySource(m *botruntime.Object) sourceSignal {
	if str(m, "replyToId") != "" {
		return sourceSignal{}
	}
	raw, _ := m.Get("parts")
	parts, ok := raw.([]any)
	if !ok {
		return sourceSignal{}
	}
	var b strings.Builder
	for _, rawPart := range parts {
		p, ok := rawPart.(*botruntime.Object)
		if !ok || str(p, "type") != "text" {
			return sourceSignal{}
		}
		b.WriteString(str(p, "text"))
	}
	plain := strings.TrimSpace(b.String())
	// Boundaries are stripped for the signal only, not on the source or for
	// repetition: "don't", numeric units and case remain part of the evidence.
	token := strings.TrimFunc(strings.ToLower(plain), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || r == '~' || r == '～'
	})
	switch token {
	case "好", "行", "对", "對", "不是", "不对", "不對", "就这个", "就這個", "可以", "同意", "不行",
		"yes", "no", "ok", "okay", "agreed", "not that", "this one", "是", "不", "嗯":
		return sourceSignal{plain: plain, contextOnly: true}
	}
	if standaloneLaugh.MatchString(token) {
		return sourceSignal{plain: plain, low: true}
	}
	var informative, knownSymbol bool
	for _, r := range plain {
		informative = informative || unicode.IsLetter(r) || unicode.IsNumber(r)
		knownSymbol = knownSymbol || strings.ContainsRune("?？✓✗✔✘✅❌👍👎", r)
	}
	if knownSymbol && !informative {
		return sourceSignal{plain: plain, contextOnly: true}
	}
	return sourceSignal{plain: plain, low: !informative}
}

// Only a neighboring learning item from the same author can make an exact
// repeated unquoted body redundant. Different authors, edits, different quotes
// and independent readings later are not treated as repetition.
func repeatsLearningSource(prior, m *botruntime.Object, signal sourceSignal) bool {
	if prior == nil || signal.plain == "" || signal.contextOnly || str(prior, "senderId") != str(m, "senderId") || str(prior, "id") == str(m, "id") {
		return false
	}
	a, e := time.Parse(time.RFC3339Nano, str(prior, "receivedAt"))
	b, other := time.Parse(time.RFC3339Nano, str(m, "receivedAt"))
	if e != nil || other != nil || !b.After(a) || b.Sub(a) > 12*time.Second {
		return false
	}
	priorSignal := classifySource(prior)
	return priorSignal.plain == signal.plain && !priorSignal.contextOnly
}
