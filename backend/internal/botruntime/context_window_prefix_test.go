package botruntime

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/promptcache"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
)

func TestContextWindowAppendDoesNotLosePrefixWhenExtractsNoLongerFit(t *testing.T) {
	const limit = 8192
	r := &Runtime{}
	opts := promptcache.Options{Enabled: true, MaxMessages: 24, RetainMessages: 2, MaxBytes: limit}
	row := func(i int, size int) *Object {
		return obj("id", fmt.Sprintf("m%d", i), "parts", []any{obj("type", "text", "text", strings.Repeat("x", size))})
	}
	selectWindow := func(rows []*Object) ([]*Object, olderContext) {
		t.Helper()
		selected, older, err := r.selectWindow("scene/decision", rows, opts, "authority", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		return selected, older
	}
	var current []*Object
	for i := 1; i <= 24; i++ {
		current = append(current, row(i, 120))
		selectWindow(current)
	}
	current = append(current, row(25, 120))
	first, extracts := selectWindow(current)
	if !slices.Equal(ids(first), []string{"m24", "m25"}) || len(extracts.rows) != 4 {
		t.Fatalf("fixture did not rotate: history=%v extracts=%v", ids(first), ids(extracts.rows))
	}
	// Leave exactly 100 bytes: enough to append without a new generation,
	// not enough for the optional extracts.
	overhead := len(mustJSON([]any{first[0], first[1], row(26, 0)}))
	current = append(current, row(26, limit-100-overhead))
	second, squeezed := selectWindow(current)
	if !slices.Equal(ids(second), []string{"m24", "m25", "m26"}) || squeezed.room != 100 {
		t.Fatalf("fixture unexpectedly rotated: history=%v room=%d", ids(second), squeezed.room)
	}

	envelope := func(rows []*Object, older olderContext) []*Object {
		payload := obj("sceneKind", "group", "messages", objects(rows), "now", "synthetic")
		setCompactContext(payload, older)
		return []*Object{
			obj("role", "developer", "content", "fixed rules"),
			obj("role", "user", "content", string(mustJSON(payload)), "contextLayout", "messages", "contextCacheBoundaries", []any{float64(1)}),
		}
	}
	plan := func(t *testing.T, in []*Object) []string {
		out, err := replyplan.ExpandContextMessages(in)
		if err != nil {
			t.Fatal(err)
		}
		var contents []string
		for _, block := range out {
			contents = append(contents, str(get(block, "content")))
		}
		return contents
	}
	wire := func(t *testing.T, in []*Object) []string {
		var messages []providerwire.Object
		for _, block := range in {
			msg, err := providerwire.DecodeObject(mustJSON(block))
			if err != nil {
				t.Fatal(err)
			}
			messages = append(messages, msg)
		}
		out, err := providerwire.ExpandContextMessages(messages)
		if err != nil {
			t.Fatal(err)
		}
		var contents []string
		for _, block := range out {
			contents = append(contents, block["content"].(string))
		}
		return contents
	}

	for _, tc := range []struct {
		name   string
		expand func(*testing.T, []*Object) []string
	}{{"planning measurement", plan}, {"provider wire", wire}} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.expand(t, envelope(first, extracts))
			b := tc.expand(t, envelope(second, squeezed))
			if len(a) != 5 || len(b) != 6 {
				t.Fatalf("unexpected block counts: %d, %d", len(a), len(b))
			}
			if !slices.Equal(a[:4], b[:4]) {
				t.Error("ordinary append changed the already-sent prefix")
			}
			if !strings.Contains(a[4], `"olderContext"`) || !strings.Contains(a[4], `"m23"`) || strings.Contains(strings.Join(b, ""), `"olderContext"`) {
				t.Error("extracts must appear only in the first request's tail")
			}
		})
	}
}
