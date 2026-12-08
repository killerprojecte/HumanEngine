package learningbatch

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
)

var localSlot = regexp.MustCompile(`^(?:我的(默认|預設|预设|常用|惯用|慣用|固定)([^：:，,。！？?!]{1,18}?)是\s*(.+)|(?i:my\s+(default|usual|preferred|regular)\s+([\p{L}][\p{L}\p{N} _-]{0,30}?)\s+is\s+(.+)))$`)
var localDurable = regexp.MustCompile(`^(?:我(?:平时|平時|通常|一般|经常|經常|长期|長期|一直|固定)(?:都)?(?:使用|用|负责|負責|玩|维护|維護)|我(?:更喜欢|更喜歡|比较喜欢|比較喜歡)|(?i:I\s+(?:usually\s+(?:use|work\s+on|play)|regularly\s+(?:use|play|maintain)|prefer))\s*)(.*)$`)
var localCorrection = regexp.MustCompile(`^(?i:(?:正式更正|更正|更正一下|纠正|糾正|修正|correction)\s*[:：]\s*)`)
var localQualification = regexp.MustCompile(`(?i)如果|假如|可能|也许|也許|好像|据说|據說|听说|聽說|别人说|別人說|开玩笑|開玩笑|反话|反話|哈哈|暂时|暫時|今晚|这次|這次|密码|密碼|密钥|密鑰|以后才|以後才|从.{1,18}开始|從.{1,18}開始|(?:明天|后天|後天|下周|下週).{0,10}(?:才|开始|開始)|\b(?:if|maybe|perhaps|might|supposedly|apparently|joking|starting|effective|from now|they said|today|tonight|for now|password|token|api key)\b`)
var localValue = regexp.MustCompile(`[\p{L}\p{N}]`)
var localDeictic = regexp.MustCompile(`(?i)^(?:它|他[们們]?|她[们們]?|[这這那](?:个|個|台|套|款|份|边|邊)|(?:it|this|that|them|him|her|there|what)\b)`)

// Group messages often omit question marks. A questionable value must use
// ordinary extraction instead of writing or superseding an explicit fact.
var localQuestionValue = regexp.MustCompile(`^(?:什么|什麼|甚么|甚麼|哪|谁|誰|怎么|怎麼|如何|是不是|不是|能不能|可不可以)|(?:还是|還是)|[吗嗎么麼呢吧]$`)

func clearLocalValue(v string) bool {
	v = strings.TrimSpace(v)
	statement := strings.TrimRightFunc(v, func(r rune) bool {
		return r == '。' || r == '.' || unicode.IsSpace(r)
	})
	return localValue.MatchString(v) && !localDeictic.MatchString(v) && !localQuestionValue.MatchString(statement)
}

// Clarity is a syntax and provenance gate, not a confidence score. Harder
// phrasing stays learnable through the ordinary residual extraction path.
func localAssertion(raw string) (content, slot string, correction bool) {
	text := strings.TrimSpace(raw)
	if text == "" || strings.ContainsAny(text, "\n\r?？!！,，;；") || localQualification.MatchString(text) || unquoted(text) != text {
		return "", "", false
	}
	if strings.Contains(strings.TrimSuffix(text, "。"), "。") || strings.Contains(text, ". ") {
		return "", "", false
	}
	cue := localCorrection.FindString(text)
	text = strings.TrimSpace(strings.TrimPrefix(text, cue))
	if m := localSlot.FindStringSubmatch(text); m != nil {
		key, field, v := m[1], m[2], m[3]
		if key == "" {
			key, field, v = strings.ToLower(m[4]), m[5], m[6]
		}
		if strings.HasSuffix(strings.TrimSpace(field), "不") || !clearLocalValue(v) {
			return "", "", false
		}
		return text, key + ":" + normalized(field), cue != ""
	}
	if cue == "" {
		if m := localDurable.FindStringSubmatch(text); m != nil && clearLocalValue(m[1]) {
			return text, "", false
		}
	}
	return "", "", false
}

func (b *batch) captureLocally(progress *Progress) ([]*Object, error) {
	residual := make([]*Object, 0, len(b.messages))
	needsModel := false
	for _, m := range b.messages {
		eligible, err := b.eligible(m)
		if err != nil {
			return nil, err
		}
		if !eligible {
			continue
		}
		if get(m, "learningContextOnly") == true {
			residual = append(residual, m)
			continue
		}
		parts := arr(get(m, "parts"))
		content, key, correction := "", "", false
		if b.ticket != nil && len(parts) == 1 && get(parts[0], "type") == "text" {
			content, key, correction = localAssertion(str(get(parts[0], "text")))
		}
		if content == "" {
			residual = append(residual, m)
			needsModel = true
			continue
		}
		id := str(get(m, "id"))
		p := obj("content", content, "kind", "fact", "sourceMessageIds", []any{id}, "subject", obj("kind", "self", "sourceMessageId", id), "epistemicKind", "explicit")
		var expected *memoryservice.LocalCorrection
		if correction {
			quote, sender := str(get(m, "replyToId")), str(get(m, "senderId"))
			if quote != "" && quote != id && sender != "" {
				if err := b.assert(); err != nil {
					return nil, err
				}
				expected, err = b.r.d.Memory.FindLocalCorrection(b.ctx, b.scene, quote, sender, func(prior string) bool {
					_, oldKey, marked := localAssertion(prior)
					return !marked && key != "" && key == oldKey && normalized(prior) != normalized(content)
				})
				if err != nil {
					return nil, err
				}
			}
			if expected == nil {
				residual = append(residual, m)
				needsModel = true
				continue
			}
			_ = p.Set("supersedesId", expected.ID)
		}
		previous := progress.Totals.SavedCount
		b.localTarget = expected
		ok, err := b.persist([]call{{"learning.propose", p}}, progress)
		b.localTarget = nil
		if err != nil {
			return nil, err
		}
		if !ok {
			b.localStopped = true
			return nil, b.ctx.Err()
		}
		if progress.Totals.SavedCount == previous {
			// If the trusted writer rejects the local interpretation, retain
			// the source for the single ordinary extraction instead of losing it.
			residual = append(residual, m)
			needsModel = true
		}
	}
	if !needsModel {
		return nil, nil
	}
	return residual, nil
}

func (b *batch) onlyContextSources(v *Object) bool {
	ids := arr(get(v, "sourceMessageIds"))
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		found := false
		for _, m := range b.messages {
			if get(m, "id") == id && get(m, "learningContextOnly") == true {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
