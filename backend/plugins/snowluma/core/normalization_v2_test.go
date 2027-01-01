package snowluma

import (
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestMarketfaceAndQQFaceFallbackNormalization(t *testing.T) {
	rawEvent := `{
		"self_id": 42,
		"message_type": "group",
		"group_id": 99,
		"user_id": 7,
		"message_id": 101,
		"time": 1700000000,
		"sender": {"nickname": "Alice"},
		"message": [
			{"type": "marketface", "data": {"url": "https://example.invalid/mf.png", "file_id": "mf-token", "summary": "[大笑]", "subType": 1}},
			{"type": "face", "data": {"id": 277}},
			{"type": "face", "data": {"id": ["13"]}}
		]
	}`
	parsed, err := jsjson.Parse(rawEvent)
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := Normalize("snowluma", "42", parsed.(*jsjson.Object), "live", "2026-10-18T04:05:06.007Z", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	partsRaw, _ := msg.Get("parts")
	parts := partsRaw.([]any)
	if len(parts) != 4 {
		t.Fatalf("parts count = %d, want 4", len(parts))
	}
	p1, _ := jsjson.Stringify(parts[1])
	if !strings.Contains(p1, `\"kind\":\"mface\"`) || !strings.Contains(p1, `\"subtype\":\"1\"`) {
		t.Fatalf("unexpected marketface metadata: %s", p1)
	}
	p2, _ := jsjson.Stringify(parts[2])
	if !strings.Contains(p2, `\"id\":\"277\"`) || !strings.Contains(p2, `\"label\":\"汪汪\"`) {
		t.Fatalf("unexpected scalar QQ face fallback: %s", p2)
	}
	p3, _ := jsjson.Stringify(parts[3])
	if !strings.Contains(p3, `\"id\":\"13\"`) || !strings.Contains(p3, `\"meaning\":\"unavailable\"`) {
		t.Fatalf("array face id must preserve source unavailable invariant: %s", p3)
	}
}
