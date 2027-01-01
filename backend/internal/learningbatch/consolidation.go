package learningbatch

import (
	"encoding/binary"
	"math"
	"strings"
)

// CosineSimilarityFloat32Bytes computes cosine similarity between two little-endian
// float32 embedding blobs, rejecting mismatched or non-finite vectors.
func CosineSimilarityFloat32Bytes(a, b []byte) (float64, bool) {
	if len(a) == 0 || len(a) != len(b) || len(a)%4 != 0 {
		return 0, false
	}
	var dot, normA, normB float64
	count := len(a) / 4
	for i := 0; i < count; i++ {
		va := float64(math.Float32frombits(binary.LittleEndian.Uint32(a[i*4:])))
		vb := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])))
		if math.IsNaN(va) || math.IsInf(va, 0) || math.IsNaN(vb) || math.IsInf(vb, 0) {
			return 0, false
		}
		dot += va * vb
		normA += va * va
		normB += vb * vb
	}
	if normA <= 0 || normB <= 0 {
		return 0, false
	}
	sim := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if math.IsNaN(sim) || math.IsInf(sim, 0) {
		return 0, false
	}
	return sim, true
}

func runeBigrams(text string) map[string]float64 {
	fp := normalized(text)
	runes := []rune(strings.ReplaceAll(fp, " ", ""))
	if len(runes) == 0 {
		return nil
	}
	grams := make(map[string]float64, len(runes))
	if len(runes) == 1 {
		grams[string(runes)] = 1
		return grams
	}
	for i := 0; i < len(runes)-1; i++ {
		grams[string(runes[i:i+2])]++
	}
	return grams
}

// TextCosineSimilarity computes character-bigram cosine similarity in [0,1]
// for CJK and Latin memory statements without external model I/O.
func TextCosineSimilarity(a, b string) float64 {
	ga, gb := runeBigrams(a), runeBigrams(b)
	if len(ga) == 0 || len(gb) == 0 {
		return 0
	}
	var dot, na, nb float64
	for k, va := range ga {
		na += va * va
		if vb, ok := gb[k]; ok {
			dot += va * vb
		}
	}
	for _, vb := range gb {
		nb += vb * vb
	}
	if na <= 0 || nb <= 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func candidateSubjectKey(args *Object) string {
	if args == nil {
		return ""
	}
	kind := str(get(args, "kind"))
	person := str(get(args, "personId"))
	if subj, ok := get(args, "subject").(*Object); ok && subj != nil {
		person += "|" + str(get(subj, "kind")) + ":" + str(get(subj, "personId"))
	}
	return kind + "#" + person
}

// consolidateBatchCalls merges near-duplicate learning.propose calls within the
// same extraction batch (same kind & subject, >= 0.92 bigram cosine similarity
// and no conflicting reconciliation target or structured relations/commitments/knowledge),
// combining sourceMessageIds so burst chats do not persist duplicate paraphrases.
func consolidateBatchCalls(calls []call) []call {
	if len(calls) < 2 {
		return calls
	}
	out := make([]call, 0, len(calls))
	for _, current := range calls {
		if current.Name != "learning.propose" || current.Arguments == nil ||
			get(current.Arguments, "mergeIntoId") != nil || get(current.Arguments, "supersedesId") != nil ||
			len(arr(get(current.Arguments, "relations"))) > 0 || get(current.Arguments, "commitment") != nil || get(current.Arguments, "knowledge") != nil {
			out = append(out, current)
			continue
		}
		content := str(get(current.Arguments, "content"))
		if content == "" {
			out = append(out, current)
			continue
		}
		key := candidateSubjectKey(current.Arguments)
		merged := false
		for i := range out {
			prior := out[i]
			if prior.Name != "learning.propose" || prior.Arguments == nil ||
				get(prior.Arguments, "mergeIntoId") != nil || get(prior.Arguments, "supersedesId") != nil ||
				len(arr(get(prior.Arguments, "relations"))) > 0 || get(prior.Arguments, "commitment") != nil || get(prior.Arguments, "knowledge") != nil {
				continue
			}
			if candidateSubjectKey(prior.Arguments) != key {
				continue
			}
			priorContent := str(get(prior.Arguments, "content"))
			if normalized(priorContent) != normalized(content) && TextCosineSimilarity(priorContent, content) < 0.92 {
				continue
			}
			combined := append([]any{}, arr(get(prior.Arguments, "sourceMessageIds"))...)
			for _, id := range arr(get(current.Arguments, "sourceMessageIds")) {
				if !contains(combined, id) && len(combined) < 8 {
					combined = append(combined, id)
				}
			}
			nextArgs := prior.Arguments.Clone()
			_ = nextArgs.Set("sourceMessageIds", combined)
			if len([]rune(content)) > len([]rune(priorContent)) {
				_ = nextArgs.Set("content", content)
			}
			out[i].Arguments = nextArgs
			merged = true
			break
		}
		if !merged {
			out = append(out, current)
		}
	}
	return out
}
