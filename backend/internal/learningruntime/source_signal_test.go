package learningruntime

import (
	"context"
	"testing"
)

func TestLearningAdmissionKeepsEvidenceWithoutQueuingNoise(t *testing.T) {
	c, _, owner, _ := newFixture(t, DefaultSettings(), nil, true)
	defer c.Dispose()
	ctx := context.Background()
	admit := func(id, text, user, quote, at, want string) {
		t.Helper()
		m := fixtureMessage("room", id, text)
		if user != "" {
			_ = m.Set("senderId", user)
		}
		if quote != "" {
			_ = m.Set("replyToId", quote)
		}
		if at != "" {
			_ = m.Set("receivedAt", at)
		}
		got, err := c.Enqueue(ctx, m)
		if err != nil || got != want {
			t.Fatalf("%s: result=%q, err=%v, want %q", id, got, err, want)
		}
		if _, ok := m.Get("learningContextOnly"); ok {
			t.Fatalf("%s: original chat row was modified", id)
		}
	}
	admit("noise-1", "哈哈哈哈！", "", "", "", "low_information")
	admit("noise-2", "😂😂", "", "", "", "low_information")
	admit("context", "不是。", "", "", "", "accepted")
	admit("quoted", "好", "", "agreement", "", "accepted")
	admit("first", "周五新办公室见", "", "", "2026-01-01T00:00:05Z", "accepted")
	admit("repeat", "周五新办公室见", "", "", "2026-01-01T00:00:07Z", "repeated_learning_content")
	admit("different-person", "周五新办公室见", "another", "", "2026-01-01T00:00:08Z", "accepted")
	admit("time", "20:30", "", "", "", "accepted")
	status := c.Status()
	if status.Accepted != 5 || status.Queued != 5 || status.Overflow != 0 {
		t.Fatalf("unexpected learning queue counters: %+v", status)
	}
	c.mu.Lock()
	first, quoted := c.queued["room"][0], c.queued["room"][1]
	c.mu.Unlock()
	if v, _ := first.Get("learningContextOnly"); v != true {
		t.Fatal("ambiguous unquoted correction lost its context-only marker")
	}
	if _, ok := quoted.Get("learningContextOnly"); ok {
		t.Fatal("quoted confirmation was downgraded")
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	counts := map[string]int{}
	for _, event := range owner.events {
		if event.Stage == "learning.admission" {
			counts[event.Reason]++
		}
	}
	if counts["low_information"] != 2 || counts["learning_context_only"] != 1 || counts["repeated_learning_content"] != 1 {
		t.Fatalf("missing usable admission diagnostics: %#v", counts)
	}
}
