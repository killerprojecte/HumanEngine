package learningbatch

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLocalLearningCapturesAndCorrectsWithZeroGenerations(t *testing.T) {
	b, reads, f := judgmentFixture(t)
	var requests atomic.Int32
	b.r.d.Models = syntheticModels(t, func(map[string]any) map[string]any { requests.Add(1); return responseCalls() })
	old := judgmentMessage(b, "first", "我的默认编辑器是 VS Code。")
	second := judgmentMessage(b, "second", "更正：我的默认编辑器是 Neovim。")
	_ = second.Set("replyToId", "first")
	weak := judgmentMessage(b, "weak", "对")
	_ = weak.Set("learningContextOnly", true)
	p := new(Progress)
	ok, err := b.r.Run(context.Background(), b.scene, []*Object{old, weak, second}, p)
	if !ok || err != nil || requests.Load() != 0 || reads.search.Load() != 0 || p.Totals.SavedCount != 2 || p.Totals.CandidateCount != 2 {
		t.Fatalf("ok=%v err=%v requests=%d search=%d progress=%+v", ok, err, requests.Load(), reads.search.Load(), p)
	}
	for _, tc := range []struct{ content, status string }{
		{"我的默认编辑器是 VS Code。", "superseded"}, {"我的默认编辑器是 Neovim。", "active"},
	} {
		var status, person string
		err = f.main.QueryRow("SELECT json_extract(value,'$.status'),person_id FROM memories WHERE content=?", tc.content).Scan(&status, &person)
		if err != nil || status != tc.status || person != "p" {
			t.Fatalf("%q: status=%q person=%q err=%v", tc.content, status, person, err)
		}
	}
	integrity(t, f)
}

func TestLocalLearningUsesResidualBatchForAmbiguity(t *testing.T) {
	b, reads, f := judgmentFixture(t)
	var requests atomic.Int32
	b.r.d.Models = syntheticModels(t, func(req map[string]any) map[string]any {
		requests.Add(1)
		msgs := judgmentWire(t, req)["messages"].([]any)
		if len(msgs) != 2 || strings.Contains(req["messages"].([]any)[1].(map[string]any)["content"].(string), "Neovim") {
			t.Errorf("model extraction must receive only residual and weak context: %v", msgs)
		}
		return responseCalls(proposal("learning.propose", "Inferred only from a bare yes.", wireMessageID(msgs, 0)), proposal("learning.propose", "An unresolved maintenance discussion.", wireMessageID(msgs, 1)))
	})
	weak := judgmentMessage(b, "weak", "对")
	_ = weak.Set("learningContextOnly", true)
	messages := []*Object{judgmentMessage(b, "locally-handled", "我平时用 Neovim。"), weak, judgmentMessage(b, "model-source", "他们刚才在讨论之前那台服务器。")}
	p := new(Progress)
	ok, err := b.r.Run(context.Background(), b.scene, messages, p)
	if !ok || err != nil || requests.Load() != 1 || reads.search.Load() != 0 || p.Totals.SavedCount != 2 || p.Totals.RejectedCount != 1 {
		t.Fatalf("ok=%v err=%v requests=%d search=%d progress=%+v", ok, err, requests.Load(), reads.search.Load(), p)
	}
	var n int
	if err = f.main.QueryRow("SELECT count(*) FROM memories WHERE content='Inferred only from a bare yes.'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("context-only witness leaked into durable memory: %d %v", n, err)
	}
}

func TestLocalAssertionDoesNotGuess(t *testing.T) {
	for _, tc := range []struct {
		text                 string
		accepted, correction bool
	}{
		{"我的常用输入法是 Rime。", true, false}, {"My default editor is Neovim.", true, false},
		{"我平时维护数据库。", true, false}, {"更正：我的常用输入法是 Rime。", true, true},
		{"我平时用 Neovim？", false, false}, {"我的默认编辑器也许是 VS Code。", false, false},
		{"我的默认编辑器是后天才开始用的那个。", false, false}, {"更正：我平时用 Emacs。", false, false},
		{"我平时用 ‘Neovim’。", false, false}, {"My default editor is Vim, but actually I prefer Zed.", false, false},
		{"我平时用那个。", false, false}, {"I usually use it.", false, false},
	} {
		content, _, corrected := localAssertion(tc.text)
		if (content != "") != tc.accepted || corrected != tc.correction {
			t.Errorf("%q: %q, correction=%v", tc.text, content, corrected)
		}
	}
}
