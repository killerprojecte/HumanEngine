package app

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/nodeicu"
)

func TestPlannerRecallQueryUsesLatestHumanAndExactQuote(t *testing.T) {
	row := func(id, sender, replyTo, text string) *jsjson.Object {
		return memoryToolObject("id", id, "senderId", sender, "replyToId", replyTo,
			"parts", []any{memoryToolObject("type", "text", "text", text)})
	}
	quotes := []*jsjson.Object{row("talk", "organizer", "", "上周拍摄在二楼"), row("other", "guest", "", "国外出差"),
		row("bot-quote", "bot", "", "A fabricated source")}
	in := []*jsjson.Object{row("t", "human", "talk", "这次还是照旧吗？"), row("bot", "bot", "other", "不相关的模型输出")}
	if got, linked := plannerRecallQuery(in, quotes); !linked || got != "这次还是照旧吗？\n上周拍摄在二楼" {
		t.Fatalf("query failed to bind to a current cue and exact quote: %q", got)
	}
	if got, linked := plannerRecallQuery([]*jsjson.Object{row("t", "human", "", "今天好冷"), row("b", "bot", "", "上次怎么办")}, quotes); linked || got != "今天好冷" {
		t.Fatal("bot text entered the topical query")
	}
	long := "上次" + strings.Repeat("字", 497) + "😀尾"
	got, _ := plannerRecallQuery([]*jsjson.Object{row("t", "human", "", long)}, nil)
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

func TestPlannerRecallRequiresEvidenceOrDistinctSemanticMatch(t *testing.T) {
	anchors, err := plannerRecallAnchors("Which rehearsal location should visitors use?")
	if err != nil {
		if errors.Is(err, nodeicu.ErrUnavailable) && os.Getenv("REQUIRE_ICU") == "" {
			t.Skip("pinned native ICU required for lexical and semantic recall ranking")
		}
		t.Fatal(err)
	}
	row := func(scope, body string, score float64) *jsjson.Object {
		return memoryToolObject("scope", memoryToolObject("kind", "scene", "sceneId", scope), "status", "active", "content", body, "score", score)
	}
	weak := row("room", "The rehearsal soundtrack is finished", .79)
	foreign := row("elsewhere", "The rehearsal location is upstairs", .99)
	if rows, ok := rankPlannerRecall("room", []*jsjson.Object{weak, foreign}, anchors, false); !ok || len(rows) != 0 {
		t.Fatalf("one topical anchor or an external record is insufficient: %v %v", rows, ok)
	}
	paraphrase := row("room", "Practice happens inside the community hall", .90)
	unclear := row("room", "Workshop happens inside the community centre", .87)
	if rows, _ := rankPlannerRecall("room", []*jsjson.Object{paraphrase, unclear}, anchors, true); len(rows) != 0 {
		t.Fatal("confusable episodes were treated as a clear match")
	}
	if rows, _ := rankPlannerRecall("room", []*jsjson.Object{paraphrase, foreign}, anchors, true); len(rows) != 1 || rows[0] != paraphrase {
		t.Fatal("strong distinct zero-overlap paraphrase did not qualify")
	}
	if atoms, err := plannerRecallAnchors("哈哈 谢谢"); err != nil || len(atoms) >= 2 {
		t.Fatalf("trivial chatter should bypass search: %v %v", atoms, err)
	}
}
