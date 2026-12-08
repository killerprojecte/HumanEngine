package app

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memorylexical"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
)

// Historical and continuity language gates the automatic lookup. Ordinary
// conversation must not scan ranked memories or send a query to a provider.
var memoryLookback = regexp.MustCompile(`(?i)(上次|上回|上周|刚才说|剛才說|之前|以前|原本|原来定|原來定|最早|还是老|還是老|照旧|照舊|记得吗|記得嗎|还记得|還記得|后来改|後來改|改到哪|改在哪|定在哪|约在哪|約在哪|往哪走|\b(?:last time|last week|previously|originally|as before|do you remember|what did we decide)\b)`)

func plannerRecallQuery(targets, quotes []*jsjson.Object) string {
	if len(targets) == 0 {
		return ""
	}
	var cues []string
	lookback := false
	linked := map[string]bool{}
	for _, target := range targets {
		if recallField(target, "senderId") == "bot" {
			continue
		}
		text := memoryMessageText(target)
		if text == "" {
			continue
		}
		cues = append(cues, text)
		lookback = lookback || memoryLookback.MatchString(text)
		if id, ok := recallField(target, "replyToId").(string); ok && id != "" {
			linked[id] = true
		}
	}
	if !lookback {
		return ""
	}
	for _, quote := range quotes {
		id, _ := recallField(quote, "id").(string)
		if linked[id] && recallField(quote, "senderId") != "bot" {
			if text := memoryMessageText(quote); text != "" {
				cues = append(cues, text)
			}
		}
	}
	// Match the public memory query's bounded input without splitting Unicode
	// code points. The latest target statement appears before optional quotes.
	units, _ := jsjson.UTF16(strings.Join(cues, "\n"))
	if len(units) > 500 {
		end := 500
		if units[end-1] >= 0xD800 && units[end-1] <= 0xDBFF {
			end--
		}
		units = units[:end]
	}
	return jsjson.FromUTF16(units)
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
	query := plannerRecallQuery(targets, quotes)
	if query == "" {
		return botruntime.PreparedPlannerMemory{}, nil
	}
	return a.readPlannerRecall(ctx, c, query)
}

func (a *Application) readPlannerRecall(ctx context.Context, c *botruntime.TurnContext, query string) (botruntime.PreparedPlannerMemory, error) {
	allowed, err := a.Engine.TurnRead.PersonalizationAllowed(ctx, c.Scene.ID)
	if err != nil || !allowed {
		return botruntime.PreparedPlannerMemory{}, err
	}
	terms, err := memorylexical.Terms(query)
	if err != nil || len(terms) == 0 {
		return botruntime.PreparedPlannerMemory{}, err
	}
	// This is a discretionary read on the reply path, not a new model stage.
	// Use the existing local ranking first, with short room for one optional
	// semantic lookup. The reply is not held for slow provider embeddings.
	lookup, cancel := context.WithTimeout(ctx, 180*time.Millisecond)
	defer cancel()
	start := time.Now()
	route := "lexical"
	records, err := a.Semantic.Memory.Search(lookup, memoryservice.Context{SceneID: c.Scene.ID}, query, "", nil)
	if err == nil {
		records = plannerRecallRecords(c.Scene.ID, records)
	}
	if err == nil && len(records) == 0 && lookup.Err() == nil {
		route = "hybrid"
		records, err = a.Learning.Owner.Search(lookup, c.Scene.ID, query)
		if err == nil {
			records = plannerRecallRecords(c.Scene.ID, records)
		}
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
		scope, _ := recallField(record, "scope").(*jsjson.Object)
		if scope == nil || recallField(scope, "kind") != "scene" || recallField(scope, "sceneId") != scene || recallField(record, "status") != "active" {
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

func recallField(row *jsjson.Object, key string) any {
	value, _ := row.Get(key)
	return value
}
