package memoryservice

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsstring"
)

func (s *Service) SetReranker(port RerankerPort) {
	if s != nil {
		s.d.Reranker = port
	}
}

// RerankPublished optionally refines ranking using the external cross-encoder
// reranker and a recency activation decay term AFTER the SQLite read snapshot
// has closed and every record has already passed Supported() and Sanitize().
func (s *Service) RerankPublished(ctx context.Context, c Context, query string, records []*Object) []*Object {
	if s == nil || s.d.Reranker == nil || c.Simulation || len(records) <= 1 {
		return records
	}
	trimmed, err := jsstring.FingerprintText(query)
	if err != nil || trimmed == "" {
		return records
	}
	docs := make([]string, len(records))
	for i, rec := range records {
		docs[i] = text(rec, "content")
	}
	scores, weight, enabled, err := s.d.Reranker.Score(ctx, trimmed, docs)
	if !enabled {
		return records
	}
	if err != nil {
		if ctx.Err() == nil && s.d.Log != nil {
			s.d.Log("warn", "memory", "memory_reranker_fallback")
		}
		return records
	}
	if len(scores) == 0 {
		return records
	}
	if math.IsNaN(weight) || math.IsInf(weight, 0) || weight < 0 || weight > 1 {
		weight = 0.65
	}
	now := time.Now().UTC()
	type item struct {
		record *Object
		score  float64
		valid  bool
	}
	ranked := make([]item, len(records))
	for i, rec := range records {
		clone := rec.Clone()
		base, valid := value(clone, "score").(float64)
		if math.IsNaN(base) || math.IsInf(base, 0) {
			base, valid = 0, false
		}
		combined := base
		if i < len(scores) && !math.IsNaN(scores[i]) && !math.IsInf(scores[i], 0) {
			recency := recencyActivation(text(clone, "learnedAt"), now)
			baseWeight := math.Max(0, 0.97-weight)
			combined = weight*scores[i] + baseWeight*base + 0.03*recency
			if !math.IsNaN(combined) && !math.IsInf(combined, 0) {
				valid = true
				_ = clone.Set("score", combined)
			}
		}
		ranked[i] = item{record: clone, score: combined, valid: valid}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.valid != b.valid {
			return a.valid
		}
		if a.valid && a.score != b.score {
			return a.score > b.score
		}
		return text(a.record, "learnedAt") > text(b.record, "learnedAt")
	})
	out := make([]*Object, len(ranked))
	for i, it := range ranked {
		out[i] = it.record
	}
	return out
}

func recencyActivation(learnedAt string, now time.Time) float64 {
	t, err := time.Parse(time.RFC3339Nano, learnedAt)
	if err != nil {
		return 0.5
	}
	days := now.Sub(t).Hours() / 24.0
	if days <= 0 {
		return 1.0
	}
	v := math.Exp(-days / 30.0)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0.5
	}
	return v
}
