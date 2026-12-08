package learningbatch

import (
	"regexp"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceadmission"
)

// reviewSources only retries strong source signals the extraction did not use.
// This also permits reviewing an omission alongside valid sibling candidates.
func (b *batch) reviewSources(calls []call) ([]*Object, error) {
	seen := map[string]bool{}
	for _, c := range calls {
		if c.Name != "learning.propose" {
			continue
		}
		v, err := b.r.schemas.parse(c.Arguments, candidateName(b.settings))
		if err == nil {
			for _, id := range arr(get(v, "sourceMessageIds")) {
				seen[str(id)] = true
			}
		}
	}
	var review []*Object
	// Preserve the native extraction's existing eight-candidate and review budgets.
	for _, m := range b.messages {
		if len(calls) == 8 || len(review) == 8 {
			break
		}
		if seen[str(get(m, "id"))] || !ExplicitDurableSignal(messageText(m, " ")) {
			continue
		}
		ok, err := b.eligible(m)
		if err != nil {
			return nil, err
		}
		if ok {
			review = append(review, m)
		}
	}
	return review, nil
}

// Unambiguous corrections still need candidate/target binding, but ordinary
// new facts and repeated exact statements don't need an extra model request.
// The writer already handles exact shared fingerprints and independent proofs.
var correctionLanguage = regexp.MustCompile(`(?i)更正|修正|说错|說錯|弄错|弄錯|改成|改为|改為|改[到去]|已经改|已經改|不再|不是[^，。！？]{1,18}[，,]而?是|不用去|\b(?:now instead|actually|changed to|moved to|correct(?:ion|ed)|no longer|not any more)\b`)

var speculativeCorrection = regexp.MustCompile(`(?i)要不|建议|建議|提议|提議|可能|或许|或許|说不定|說不定|\b(?:maybe|perhaps|should we|what if|would|could)\b`)

func hasCorrectionSignal(text string) bool {
	plain := unquoted(text)
	if speculativeCorrection.MatchString(plain) {
		return false
	}
	return ExplicitDurableSignal(plain) || (!denySignal.MatchString(plain) && correctionLanguage.MatchString(plain))
}

func (b *batch) reconcileScope(calls []call, repairable map[int]bool) ([]any, TargetScope, error) {
	if b.ticket == nil {
		return nil, TargetScope{}, nil
	}
	var candidates []*Object
	sources := map[string]*Object{}
	for _, m := range b.messages {
		if hasCorrectionSignal(messageText(m, " ")) {
			sources[str(get(m, "id"))] = m
		}
	}
	if len(sources) == 0 {
		return nil, TargetScope{}, nil
	}
	for i, c := range calls {
		if c.Name != "learning.propose" || repairable[i] {
			continue
		}
		v, err := b.r.schemas.parse(c.Arguments, candidateName(b.settings))
		if err != nil {
			continue
		}
		bad, err := b.r.d.Reads.UnsupportedPronouns(b.ctx, b.scene, v, b.evidence)
		if err != nil {
			return nil, TargetScope{}, err
		}
		source := withSources(v, b.scene, b.evidence)
		attr := sourceadmission.ResolveSubject(obj("sceneId", b.scene, "simulation", false, "botUserId", "bot", "sourceEvidence", b.evidence), source)
		if bad || get(attr, "ok") != true {
			continue
		}
		needsReview := false
		for _, id := range arr(get(v, "sourceMessageIds")) {
			m := sources[str(id)]
			if m == nil {
				continue
			}
			current, err := b.eligible(m)
			if err != nil {
				return nil, TargetScope{}, err
			}
			if current {
				needsReview = true
				break
			}
		}
		if !needsReview {
			continue
		}
		_ = v.Set("candidateIndex", float64(i))
		candidates = append(candidates, v)
	}
	if len(candidates) == 0 {
		return nil, TargetScope{}, nil
	}
	// Don't submit an embedding query before extraction. Source-only extraction
	// does not use search results, and an empty/invalid batch would pay for it.
	// One bounded embedding query for the candidates in this judgment,
	// never one query for each candidate or unrelated chat in the batch.
	parts := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		parts = append(parts, str(get(candidate, "content")))
	}
	if err := b.assert(); err != nil {
		return nil, TargetScope{}, err
	}
	related, err := b.r.d.Reads.Search(b.ctx, b.scene, sliceUTF16(strings.Join(parts, " "), 4000))
	if err != nil {
		return nil, TargetScope{}, err
	}
	scope, err := b.r.d.Reads.Targets(b.ctx, b.scene, candidates, related, b.evidence)
	if err != nil {
		return nil, TargetScope{}, err
	}
	if scope.Coverage == "capped" {
		b.r.log("warn", "learning_reconciliation_targets_capped")
	}
	wire := []any{}
	for _, candidate := range candidates {
		i := get(candidate, "candidateIndex")
		for _, t := range scope.Targets {
			if normalized(str(get(t, "content"))) != normalized(str(get(candidate, "content"))) && get(t, "canRevise") == true && contains(arr(get(t, "candidateIndexes")), i) {
				wire = append(wire, obj("candidateIndex", i, "candidate", candidate))
				break
			}
		}
	}
	return wire, scope, nil
}

func (b *batch) applyReviews(calls, results []call, review []*Object) []call {
	allowed := make(map[string]bool, len(review))
	for _, m := range review {
		allowed[str(get(m, "id"))] = true
	}
	for _, c := range results {
		if c.Name != "learning.review_empty" || len(calls) == 8 || len(allowed) == 0 {
			continue
		}
		v, err := b.r.schemas.parse(c.Arguments, candidateName(b.settings))
		valid := err == nil
		if valid {
			for _, id := range arr(get(v, "sourceMessageIds")) {
				if !allowed[str(id)] {
					valid = false
					break
				}
			}
		}
		if valid {
			calls = append(calls, call{"learning.propose", v})
		} else {
			b.r.log("warn", "learning_empty_extraction_review_rejected")
		}
	}
	return calls
}

func (b *batch) adjudicate(calls []call) ([]call, error) {
	review, err := b.reviewSources(calls)
	if err != nil {
		return nil, err
	}
	repairs, repairable, err := b.prepareRepairs(calls)
	if err != nil {
		return nil, err
	}
	reconcile, scope, err := b.reconcileScope(calls, repairable)
	if err != nil {
		return nil, err
	}
	if len(review)+len(repairs)+len(reconcile) == 0 {
		b.skipped("learning.judgment", "no_learning_judgment_tasks", "learning.persist")
		return calls, nil
	}

	instructions := "Return one learning.judgment tool call. Group independent decisions into reviews, repairs, and reconciliations. For each result use only that job's evidence; never borrow evidence across job types or candidate windows. Reconciliation can address only the immutable candidates offered under reconciliationCandidates; reviewed or repaired output does not extend that set. Return an empty array or omit a category with no supported decisions."
	payload := obj("now", b.now(), "timezone", b.settings.Timezone)
	properties := map[string]any{}
	add := func(key, schema, description string, maxItems int) {
		item := make(map[string]any, len(b.r.schemas.raw[schema]))
		for k, v := range b.r.schemas.raw[schema] {
			if k != "$schema" {
				item[k] = v
			}
		}
		properties[key] = map[string]any{"type": "array", "description": description, "maxItems": maxItems, "items": item}
	}
	if len(review) != 0 {
		_ = payload.Set("reviewMessages", subjectMessages(review, b.settings.KnowledgeEnabled))
		instructions += "\nReview jobs: " + strings.NewReplacer("Review an empty extraction once", "Review omitted explicit signals once", "Use learning.review_empty", "Add to reviews").Replace(b.r.schemas.prompts["extraction1"])
		add("reviews", candidateName(b.settings), "Review only the omitted evidence under reviewMessages", 8-len(calls))
	}
	if len(repairs) != 0 {
		_ = payload.Set("repairCandidates", repairs)
		instructions += "\nRepair jobs: " + strings.ReplaceAll(b.r.schemas.prompts["repair0"], "Use learning.repair", "Add to repairs")
		add("repairs", "learning.repair", "Re-extract neutral content from the supplied immutable source window", len(repairs))
	}
	if len(reconcile) != 0 {
		_ = payload.Set("reconciliationCandidates", reconcile)
		_ = payload.Set("relatedMemories", objects(scope.Targets))
		_ = payload.Set("targetCoverage", scope.Coverage)
		_ = payload.Set("targetLimits", scope.Limits)
		instructions += "\nReconciliation jobs: " + strings.ReplaceAll(b.r.schemas.prompts["reconciliation0"], "Use learning.reconcile", "Add to reconciliations")
		add("reconciliations", "learning.reconcile", "Choose an authorized target without rewriting the candidate or its evidence", len(reconcile))
	}
	instructions += "\n" + b.subjectPrompt()
	tools := []map[string]any{tool("learning.judgment", "Resolve all offered memory tasks in one tool call", map[string]any{
		"type": "object", "properties": properties, "additionalProperties": false,
	})}
	results, err := b.observedComplete("learning.judgment", "learning", "learning.persist", "resultCount", map[string]int{"reviewCount": len(review), "repairCount": len(repairs), "reconcileCount": len(reconcile)}, instructions, payload, tools)
	if err != nil {
		// This pass is discretionary. No coordinator-level replay on provider
		// failure; valid extraction candidates still proceed to persistence.
		b.r.log("warn", "learning_judgment_unavailable")
		return calls, nil
	}
	if err := b.applyRepairs(calls, results, repairable); err != nil {
		return nil, err
	}
	// Targets already carry candidate-scoped admission. Repair windows were not
	// exposed for reconciliation, and reviewed items are appended afterwards.
	reconcilable := map[int]bool{}
	for _, item := range reconcile {
		i, ok := index(get(item, "candidateIndex"))
		if ok {
			reconcilable[i] = true
		}
	}
	applyReconciliation(calls, results, scope, reconcilable)
	return b.applyReviews(calls, results, review), nil
}

// ProjectTargets exposes only relevant, sanitized fields from the native
// nested reconciliation read port. A live scene's learned claims, not manual
// rows or shared public content, are mutation candidates for this batch.
func ProjectTargets(scene string, scope memoryservice.LearningTargets) TargetScope {
	targets := make([]*Object, 0, len(scope.Targets))
	for _, target := range scope.Targets {
		record, _ := get(target, "memory").(*Object)
		if record == nil {
			continue
		}
		recordScope := get(record, "scope")
		canRevise := get(recordScope, "kind") == "scene" && get(recordScope, "sceneId") == scene &&
			get(record, "origin") == "learned" && get(record, "locked") != true &&
			get(record, "status") == "active" && get(record, "lineageStatus") == "verified"
		out := obj("id", get(record, "id"), "content", sliceUTF16(str(get(record, "content")), 3000), "kind", get(record, "kind"),
			"scope", recordScope, "origin", get(record, "origin"), "status", get(record, "status"),
			"lineageStatus", get(record, "lineageStatus"), "locked", get(record, "locked"), "canRevise", canRevise,
			"candidateIndexes", get(target, "candidateIndexes"))
		for _, k := range []string{"occurredAt", "learnedAt", "validFrom", "validUntil"} {
			if val, ok := record.Get(k); ok {
				_ = out.Set(k, val)
			}
		}
		targets = append(targets, out)
	}
	return TargetScope{Targets: targets, Coverage: scope.Coverage, Limits: scope.Limits}
}
