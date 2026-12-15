//go:build humanengine_icu && cgo

package topiccollation

import (
	"bytes"
	"strings"
	"testing"
)

func TestRequestedSortKeysRemainDetached(t *testing.T) {
	r, err := NewRequested("en-US")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	v := "2026-12-15T13:00:00.123Z"
	key, err := r.SortKey(v)
	if err != nil {
		t.Fatal(err)
	}
	stable := bytes.Clone(key)
	for _, v := range []string{"2026-01-01T00:00:00.000Z", "2026-01-01\x00T00:00:00.000Z", "粤语旧数据", strings.Repeat("x日", 256)} {
		next, err := r.SortKey(v)
		if err != nil || len(next) == 0 || bytes.Equal(next, stable) {
			t.Fatalf("unexpected native key for %q: %v", v, err)
		}
	}
	if !bytes.Equal(key, stable) {
		t.Fatal("an earlier disclosed key was modified")
	}
}

func BenchmarkRequestedTimestampSortKey(b *testing.B) {
	r, err := NewRequested("en-US")
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()
	for b.Loop() {
		key, err := r.SortKey("2026-12-15T13:00:00.123Z")
		if err != nil || len(key) == 0 {
			b.Fatal(err)
		}
	}
}
