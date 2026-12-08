package app

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memorylexical"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
)

// Build recall from the latest real speaker and an exact linked quote, not from
// phrases requesting history. Targets are already in transcript order.
func plannerRecallQuery(targets, quotes []*jsjson.Object) (string, bool) {
	for i := len(targets) - 1; i >= 0; i-- {
		target := targets[i]
		if recallField(target, "senderId") == "bot" {
			continue
		}
		query := memoryMessageText(target)
		if query == "" {
			return "", false
		}
		linked := false
		if id, _ := recallField(target, "replyToId").(string); id != "" {
			for _, quote := range quotes {
				if recallField(quote, "id") != id || recallField(quote, "senderId") == "bot" {
					continue
				}
				if text := memoryMessageText(quote); text != "" {
					query += "\n" + text
					linked = true
				}
				break
			}
		}
		// Match the public memory query's bounded input without splitting Unicode.
		units, _ := jsjson.UTF16(query)
		if len(units) > 500 {
			end := 500
			if units[end-1] >= 0xD800 && units[end-1] <= 0xDBFF {
				end--
			}
			units = units[:end]
		}
		return jsjson.FromUTF16(units), linked
	}
	return "", false
}

// Restrict to substantive lexical anchors. This excludes function words and
// common chat words, but contains no intent/recall-phrase table.
const recallStopWords = " a an the and are as at be by can could did do does for from had has have how in into is it its may me my of on or our please should some than that their them there these they this those to up us was we were what when where which who will with would you your today hello okay thanks think really just 今天 明天 昨天 现在 目前 感觉 觉得 谢谢 哈哈 呵呵 可以 要不要 好像 是不是 这次 那次 "

func plannerRecallAnchors(text string) ([]string, error) {
	terms, err := memorylexical.Terms(text)
	if err != nil {
		return nil, err
	}
	anchors := make([]string, 0, len(terms))
	for _, term := range terms {
		if strings.Contains(recallStopWords, " "+term+" ") {
			continue
		}
		han, letter := false, false
		for _, r := range term {
			han = han || unicode.Is(unicode.Han, r)
			letter = letter || unicode.IsLetter(r)
		}
		if letter && (han || utf8.RuneCountInString(term) >= 4) {
			anchors = append(anchors, term)
		}
	}
	// A long ICU run and the words inside it are not independent support.
	// Choose the more specific unit first when comparing actual matches.
	sort.SliceStable(anchors, func(i, j int) bool { return len(anchors[i]) > len(anchors[j]) })
	return anchors, nil
}

func plannerRecallOverlap(anchors []string, content string) int {
	terms, err := memorylexical.Terms(content)
	if err != nil {
		return 0
	}
	available := make(map[string]bool, len(terms))
	for _, term := range terms {
		available[term] = true
	}
	var matched []string
	for _, anchor := range anchors {
		if !available[anchor] {
			continue
		}
		independent := true
		for _, term := range matched {
			if strings.Contains(term, anchor) {
				independent = false
				break
			}
		}
		if independent {
			matched = append(matched, anchor)
		}
	}
	return len(matched)
}

func rankPlannerRecall(scene string, candidates []*jsjson.Object, anchors []string, hybrid bool) (strong []*jsjson.Object, weak bool) {
	type ranked struct {
		record  *jsjson.Object
		matches int
		score   float64
	}
	var selected, semanticOnly []ranked
	for _, record := range candidates {
		if !eligiblePlannerRecallRecord(scene, record) {
			continue
		}
		content, _ := recallField(record, "content").(string)
		matches := plannerRecallOverlap(anchors, content)
		weak = weak || matches > 0
		score, _ := recallField(record, "score").(float64)
		// Search utility can add at most .2 for a valid confidence and
		// importance, so .8 requires substantial lexical/semantic relevance.
		if matches >= 2 || hybrid && matches > 0 && score >= .8 {
			selected = append(selected, ranked{record, matches, score})
		} else if hybrid && matches == 0 {
			semanticOnly = append(semanticOnly, ranked{record, 0, score})
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].matches != selected[j].matches {
			return selected[i].matches > selected[j].matches
		}
		return selected[i].score > selected[j].score
	})
	for _, item := range selected {
		strong = append(strong, item.record)
	}
	if len(strong) == 0 && len(semanticOnly) != 0 {
		sort.SliceStable(semanticOnly, func(i, j int) bool { return semanticOnly[i].score > semanticOnly[j].score })
		// A zero-overlap paraphrase may be recalled, but not when two
		// confusable episodes score nearly the same. Keep a single clear match.
		if semanticOnly[0].score >= .82 && (len(semanticOnly) == 1 || semanticOnly[0].score-semanticOnly[1].score >= .06) {
			strong = append(strong, semanticOnly[0].record)
		}
	}
	return strong, weak
}

func memoryMessageText(row *jsjson.Object) string {
	parts, _ := recallField(row, "parts").([]any)
	var s strings.Builder
	for _, part := range parts {
		o, ok := part.(*jsjson.Object)
		if !ok || recallField(o, "type") != "text" {
			continue
		}
		if text, ok := recallField(o, "text").(string); ok {
			s.WriteString(text)
		}
	}
	return strings.TrimSpace(s.String())
}

func (a *Application) recallForPlanner(ctx context.Context, c *botruntime.TurnContext, targets, quotes []*jsjson.Object) (botruntime.PreparedPlannerMemory, error) {
	if c.Mode != "real" || c.Scene.Kind != "group" {
		return botruntime.PreparedPlannerMemory{}, nil
	}
	query, linked := plannerRecallQuery(targets, quotes)
	if query == "" {
		return botruntime.PreparedPlannerMemory{}, nil
	}
	return a.readPlannerRecall(ctx, c, query, linked)
}

func (a *Application) readPlannerRecall(ctx context.Context, c *botruntime.TurnContext, query string, linked bool) (botruntime.PreparedPlannerMemory, error) {
	allowed, err := a.Engine.TurnRead.PersonalizationAllowed(ctx, c.Scene.ID)
	if err != nil || !allowed {
		return botruntime.PreparedPlannerMemory{}, err
	}
	anchors, err := plannerRecallAnchors(query)
	if err != nil || len(anchors) < 2 {
		return botruntime.PreparedPlannerMemory{}, err
	}
	// This is a discretionary read on the reply path, not a new model stage.
	// Use the existing local ranking first, with short room for one optional
	// semantic lookup. The reply is not held for slow provider embeddings.
	lookup, cancel := context.WithTimeout(ctx, 180*time.Millisecond)
	defer cancel()
	start := time.Now()
	route := "lexical"
	candidates, err := a.Semantic.Memory.Search(lookup, memoryservice.Context{SceneID: c.Scene.ID}, query, "", nil)
	var records []*jsjson.Object
	if err == nil {
		var weak bool
		records, weak = rankPlannerRecall(c.Scene.ID, candidates, anchors, false)
		// Concrete questions get one indexed attempt even when the wording
		// has no lexical overlap. Don't embed casual statements or redo
		// lexical retrieval just because the vector index is unavailable.
		concrete := len(anchors) >= 3 && strings.ContainsAny(query, "?？")
		if len(records) == 0 && (linked && weak || concrete) && lookup.Err() == nil {
			route = "hybrid"
			candidates, err = a.Learning.Owner.SearchIndexed(lookup, c.Scene.ID, query)
			if err == nil {
				records, _ = rankPlannerRecall(c.Scene.ID, candidates, anchors, true)
			}
		}
		records = plannerRecallRecords(c.Scene.ID, records)
	}
	if err != nil || lookup.Err() != nil {
		emit(a.options.Logs, observability.Event{Level: "info", Module: "memory", Code: "automatic_recall_unavailable", SceneID: c.Scene.ID, TurnID: c.TurnID,
			Diagnostic: &observability.Diagnostic{Summary: "Automatic memory lookup unavailable", Operation: "memory.recall"}, Fields: map[string]any{"lookup": route}})
		return botruntime.PreparedPlannerMemory{}, nil
	}
	if len(records) == 0 {
		return botruntime.PreparedPlannerMemory{}, nil
	}
	// Use the same exact memory exposure guards as an explicit search receipt.
	// Preparation is not a delivery: the planner may reject the packet for its
	// own byte budget before it books any source or memory identifier.
	if _, err := a.Engine.TurnRead.Begin(lookup, c); err != nil {
		if lookup.Err() != nil {
			return botruntime.PreparedPlannerMemory{}, nil
		}
		return botruntime.PreparedPlannerMemory{}, err
	}
	prepared, err := a.MemoryExposure.Prepare(lookup, c, records)
	if err != nil || len(prepared) == 0 {
		if lookup.Err() != nil {
			return botruntime.PreparedPlannerMemory{}, nil
		}
		return botruntime.PreparedPlannerMemory{}, err
	}
	return botruntime.PreparedPlannerMemory{Records: prepared, Commit: func(ctx context.Context) (bool, error) {
		selected := memoryToolArray(prepared)
		exposed, err := a.MemoryExposure.Commit(ctx, c, selected)
		if err != nil || len(exposed) != len(selected) {
			return false, err
		}
		emit(a.options.Logs, observability.Event{Level: "info", Module: "memory", Code: "automatic_recall_ready", SceneID: c.Scene.ID, TurnID: c.TurnID, DurationMS: float64(time.Since(start).Microseconds()) / 1000,
			Diagnostic: &observability.Diagnostic{Summary: "Automatic memory evidence ready", Operation: "memory.recall"}, Fields: map[string]any{"lookup": route, "recordCount": len(exposed)}})
		return true, nil
	}}, nil
}

// The injected evidence is a small, separate prompt-tail packet, never the
// full tool page. Keep qualifiers and evidence intact rather than clipping text.
func plannerRecallRecords(scene string, records []*jsjson.Object) []*jsjson.Object {
	const packetBytes, packetRecords = 1800, 3
	var out []*jsjson.Object
	bytes := 0
	for _, record := range records {
		if !eligiblePlannerRecallRecord(scene, record) {
			continue
		}
		wire, err := jsjson.Stringify(record)
		if err != nil || bytes+len(wire) > packetBytes {
			continue
		}
		out = append(out, record)
		bytes += len(wire)
		if len(out) == packetRecords {
			break
		}
	}
	return out
}

func eligiblePlannerRecallRecord(scene string, record *jsjson.Object) bool {
	scope, _ := recallField(record, "scope").(*jsjson.Object)
	return scope != nil && recallField(scope, "kind") == "scene" && recallField(scope, "sceneId") == scene && recallField(record, "status") == "active"
}

func recallField(row *jsjson.Object, key string) any {
	value, _ := row.Get(key)
	return value
}
