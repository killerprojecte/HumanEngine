package app

import (
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestPlannerRecallQueryUsesCurrentHumanCueAndItsQuote(t *testing.T) {
	row := func(id, sender, replyTo, text string) *jsjson.Object {
		return memoryToolObject("id", id, "senderId", sender, "replyToId", replyTo,
			"parts", []any{memoryToolObject("type", "text", "text", text)})
	}
	quotes := []*jsjson.Object{row("talk", "organizer", "", "上周拍摄在二楼"), row("other", "guest", "", "国外出差"),
		row("bot-quote", "bot", "", "A fabricated source")}
	in := []*jsjson.Object{row("t", "human", "talk", "这次还是照旧吗？"), row("bot", "bot", "other", "不相关的模型输出")}
	if got := plannerRecallQuery(in, quotes); got != "这次还是照旧吗？\n上周拍摄在二楼" {
		t.Fatalf("query failed to bind to a current cue and exact quote: %q", got)
	}
	if got := plannerRecallQuery([]*jsjson.Object{row("t", "human", "", "今天好冷"), row("b", "bot", "", "上次怎么办")}, quotes); got != "" {
		t.Fatal("casual chatter or a bot's own words triggered retrieval")
	}
	long := "上次" + strings.Repeat("字", 497) + "😀尾"
	got := plannerRecallQuery([]*jsjson.Object{row("t", "human", "", long)}, nil)
	if got != "上次"+strings.Repeat("字", 497) {
		t.Fatalf("query cut a unicode scalar: %q", got[len(got)-min(len(got), 12):])
	}
}

func TestPlannerRecallPacketIsScopedAndDoesNotTrimEvidence(t *testing.T) {
	rec := func(id, scopeKind, sceneID, status, content string) *jsjson.Object {
		return memoryToolObject("id", id, "scope", memoryToolObject("kind", scopeKind, "sceneId", sceneID),
			"status", status, "content", content, "validFrom", "2027-01-01T00:00:00Z")
	}
	active := rec("a", "scene", "room", "active", "Current")
	got := plannerRecallRecords("room", []*jsjson.Object{rec("b", "scene", "elsewhere", "active", "Foreign"),
		rec("c", "scene", "room", "disputed", "Not confirmed"), rec("d", "scene", "room", "superseded", "Old"),
		rec("e", "shared", "room", "active", "Global"), rec("f", "scene", "room", "active", strings.Repeat("abc", 2000)), active})
	if len(got) != 1 || got[0] != active {
		t.Fatalf("packet exposed a non-current or out-of-scope item: %+v", got)
	}
}
