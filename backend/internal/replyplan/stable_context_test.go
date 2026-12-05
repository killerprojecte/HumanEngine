package replyplan

import (
	"strings"
	"testing"
)

func TestStableProjectionDoesNotRenumberEvidence(t *testing.T) {
	s := "fixture-scene"
	first, second := NewStableContextProjection(s), NewStableContextProjection(s)
	long := "a reference that cannot pass as a short reference"
	alias, err := first.register("m", long)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = second.register("m", "a different long reference registered first"); err != nil {
		t.Fatal(err)
	}
	again, err := second.register("m", long)
	if err != nil || alias != again {
		t.Fatalf("renumbered reference: %s %s %v", alias, again, err)
	}
	fresh := NewStableContextProjection(s)
	if _, err = fresh.restore("m", alias); err == nil {
		t.Fatal("unprojected alias can be restored")
	}
	other := NewStableContextProjection("another-scene")
	if otherAlias, e := other.register("m", long); e != nil || otherAlias == alias {
		t.Fatal("same opaque ID across scenes", otherAlias, e)
	}
}

func TestStableContextKeepsVolatileEvidenceInLastBlock(t *testing.T) {
	authority := obj(member("role", "developer"), member("content", "fixed rules"))
	makeTurn := func(p string, rows int) []*Object {
		t.Helper()
		wire, err := ExpandContextMessages([]*Object{
			authority, obj(member("role", "user"), member("content", p), member("contextLayout", "evidence"), member("contextStableRows", float64(rows))),
		})
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	a := makeTurn(`{"evidence":[{"id":"a"},{"id":"quote1"}],"now":"t1"}`, 1)
	b := makeTurn(`{"evidence":[{"id":"a"},{"id":"b"},{"id":"quote2"}],"now":"t2"}`, 2)
	if len(a) != 3 || len(b) != 4 || get(a[0], "role") != "developer" || get(a[0], "content") != get(b[0], "content") || get(a[1], "content") != get(b[1], "content") {
		t.Fatal("authority or history prefix not preserved")
	}
	if !strings.Contains(str(get(a[2], "content")), "quote1") || !strings.Contains(str(get(b[3], "content")), "quote2") {
		t.Fatal("supporting evidence did not remain in volatile tail")
	}
}
