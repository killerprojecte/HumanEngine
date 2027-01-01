package learningbatch

import (
	"encoding/binary"
	"math"
	"testing"
)

func encodeVec32(vals ...float32) []byte {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
	}
	return b
}

func TestConsolidateBatchCallsAndShortSemanticPreservation(t *testing.T) {
	// Short semantic facts (< 4 runes like "不吃辣" / "猫过敏") must be preserved intact.
	shortCalls := []call{
		{Name: "learning.propose", Arguments: obj("kind", "fact", "personId", "u1", "content", "不吃辣", "sourceMessageIds", []any{"m1"})},
		{Name: "learning.propose", Arguments: obj("kind", "fact", "personId", "u1", "content", "猫过敏", "sourceMessageIds", []any{"m2"})},
	}
	kept := consolidateBatchCalls(shortCalls)
	if len(kept) != 2 {
		t.Fatalf("short semantic facts were wrongly dropped or merged: %d", len(kept))
	}

	// Near-identical paraphrases in one batch merge sourceMessageIds cleanly.
	dupCalls := []call{
		{Name: "learning.propose", Arguments: obj("kind", "fact", "personId", "u1", "content", "Alice 平时对花生严重过敏不能吃花生酱", "sourceMessageIds", []any{"m1"})},
		{Name: "learning.propose", Arguments: obj("kind", "fact", "personId", "u1", "content", "Alice 平时对花生严重过敏，不能吃花生酱", "sourceMessageIds", []any{"m2"})},
		{Name: "learning.propose", Arguments: obj("kind", "fact", "personId", "u2", "content", "Alice 平时对花生严重过敏不能吃花生酱", "sourceMessageIds", []any{"m3"})},
	}
	merged := consolidateBatchCalls(dupCalls)
	if len(merged) != 2 {
		t.Fatalf("expected 2 calls after same-subject dedup, got %d", len(merged))
	}
	ids := arr(get(merged[0].Arguments, "sourceMessageIds"))
	if len(ids) != 2 || ids[0] != "m1" || ids[1] != "m2" {
		t.Fatalf("unexpected merged sourceMessageIds: %v", ids)
	}

	sim, ok := CosineSimilarityFloat32Bytes(encodeVec32(1, 0, 0), encodeVec32(1, 0, 0))
	if !ok || math.Abs(sim-1.0) > 1e-6 {
		t.Fatalf("expected cosine=1, got %v ok=%v", sim, ok)
	}
	if _, ok := CosineSimilarityFloat32Bytes(encodeVec32(float32(math.NaN()), 1), encodeVec32(1, 1)); ok {
		t.Fatal("NaN vector must be rejected")
	}
}
