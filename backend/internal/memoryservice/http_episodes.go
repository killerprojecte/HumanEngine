package memoryservice

import (
	"context"
	"errors"
	"net/http"
	"sort"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/experienceview"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryread"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryworkspace"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/workingset"
)

type EpisodesQuery struct{ SceneID, PersonID string }
type EpisodesAdminRead func(context.Context, *EpisodesQuery, func(int, []byte) error) (bool, error)

type episodesFlags struct{ real, enabled, commitments bool }

func loadEpisodesFlags(r *assertions.Reader, schemas *contract.Schemas, scene, feature string) (flags episodesFlags, err error) {
	flags.real, err = realPeopleScene(r, scene)
	if err != nil || !flags.real {
		return
	}
	raw, exists, err := r.SettingsInput()
	if err != nil {
		return flags, err
	}
	input := contract.DefaultSettingsInput()
	if exists {
		input = []byte(raw)
	}
	settings, err := schemas.Parse("Settings", input)
	if err != nil {
		return flags, err
	}
	flags.enabled = settings[feature] == true
	flags.commitments = settings["memoryCommitmentsEnabled"] == true && settings["memoryCommitmentsAnswerEnabled"] == true
	return flags, nil
}

// BindEpisodesAdminRead retains support cleanup and projects current evidence
// without warming the working set. Publication verifies each selected revision.
func (s *Service) BindEpisodesAdminRead(publisher *recovery.ReadPublisher, schemas *contract.Schemas) (EpisodesAdminRead, error) {
	publish, err := s.d.Commitments.BindPreparedCurrent(publisher, s.d.Assertions, s.d.Authority)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, q *EpisodesQuery, emit func(int, []byte) error) (bool, error) {
		var initial episodesFlags
		var page *Object
		if q != nil {
			if err := s.readAssertions(ctx, s.d.Assertions, func(r *assertions.Reader) (err error) {
				initial, err = loadEpisodesFlags(r, schemas, q.SceneID, "memoryEpisodesEnabled")
				return err
			}); err != nil {
				return false, err
			}
			if initial.real && initial.enabled {
				if err := s.RefreshSupport(ctx); err != nil {
					return true, err
				}
				var err error
				page, err = s.prepareEpisodes(ctx, *q, initial.commitments, false)
				if err != nil {
					return true, err
				}
			}
		}
		started, allowPlans := false, false
		status := http.StatusOK
		err := publish(recovery.WithWorkspaceRepin(ctx), func(*assertions.Reader, commitments.Context) (bool, error) {
			return allowPlans, nil
		}, func(r *assertions.Reader, read *commitments.ReadService, _ commitments.PublicationQuery) ([]byte, error) {
			started = true
			status = http.StatusOK
			allowPlans = false
			if q == nil {
				status = http.StatusBadRequest
				return []byte(`{"error":"Invalid request"}`), nil
			}
			flags, err := loadEpisodesFlags(r, schemas, q.SceneID, "memoryEpisodesEnabled")
			if err != nil {
				return nil, err
			}
			if !flags.real {
				status = http.StatusNotFound
				return []byte(`{"error":"Scene unavailable"}`), nil
			}
			if !flags.enabled {
				return projectAdminEpisodes(disabledEpisodes(), false)
			}
			allowPlans = flags.commitments
			if page == nil || initial.commitments != flags.commitments {
				return nil, errors.New("memory_episodes_changed")
			}
			resolver, err := memoryworkspace.NewResolver(read, s.d.Authority.DateParser)
			if err != nil {
				return nil, err
			}
			fresh := experienceview.Verify(q.SceneID, page, func(scene string, refs *Object) (*Object, error) {
				return resolveEpisodeEntries(commitments.Context{SceneID: scene}, read, resolver, refs)
			})
			if !fresh {
				return nil, errors.New("memory_episodes_changed")
			}
			return projectAdminEpisodes(page, true)
		}, func(body []byte) error { return emit(status, body) })
		return started, err
	}, nil
}

func disabledEpisodes() *Object {
	return epObj("items", []any{}, "coverage", epObj("status", "complete", "returned", float64(0), "omittedEntries", float64(0)),
		"interpretation", "independent_qualified_records_not_synthesized_episodes", "sourceBodyCoverage", "unavailable")
}

type workspaceCandidates struct {
	assertions, plans                 []any
	assertionsCoverage, plansCoverage string
	selections                        []workingset.Selection
}

func (s *Service) prepareEpisodes(ctx context.Context, q EpisodesQuery, allowPlans, maintain bool) (*Object, error) {
	input, err := s.prepareWorkspaceCandidates(ctx, q, true, allowPlans, nil, maintain)
	if err != nil {
		return nil, err
	}
	page, err := experienceview.Project(epObj("sceneId", q.SceneID, "simulation", false, "assertions", input.assertions,
		"commitments", input.plans, "upstreamCoverage", epObj("assertions", input.assertionsCoverage, "commitments", input.plansCoverage)))
	if err != nil || !maintain {
		return page, err
	}
	return page, s.refreshWorkspaceMetadata(ctx, q.SceneID, input.selections)
}

func (s *Service) prepareWorkspaceCandidates(ctx context.Context, q EpisodesQuery, experienceOnly, allowPlans bool, lifecycle *string, maintain bool) (out workspaceCandidates, err error) {
	scene := Context{SceneID: q.SceneID}
	input := memoryread.Input{SceneID: q.SceneID, PersonID: q.PersonID, SceneOnly: true}
	if experienceOnly {
		input.Kind = "experience"
	}
	if maintain {
		if err := s.RefreshSupport(ctx); err != nil {
			return out, err
		}
	}
	limited := false
	selectRows := func(candidates []*Object) ([]*Object, error) {
		candidates = episodeCandidates(candidates, q, experienceOnly)
		var compareErr error
		sort.SliceStable(candidates, func(i, j int) bool {
			if compareErr != nil {
				return false
			}
			a, b := candidates[i], candidates[j]
			var order int
			var err error
			if left, right := text(b, "learnedAt"), text(a, "learnedAt"); left != right {
				order, err = s.d.Authority.Compare(left, right)
			}
			if err == nil && order == 0 {
				order, err = s.d.Authority.Compare(text(a, "id"), text(b, "id"))
			}
			compareErr = err
			return order < 0
		})
		if compareErr != nil {
			return nil, compareErr
		}
		limited = len(candidates) > 28
		return candidates[:min(len(candidates), 28)], nil
	}
	var candidates []*Object
	var refs []Reference
	refsReady := false
	if maintain {
		candidates, err = s.read(ctx, s.d.Assertions, input)
		if err == nil {
			candidates, err = selectRows(candidates)
		}
	} else {
		rank := func(r *assertions.Reader) error {
			read, e := memoryread.New(r, s.d.Authority)
			if e != nil {
				return e
			}
			candidates, limited, e = read.WorkspacePage(input, 28, func(record *Object) bool {
				return workspaceRecordMatches(record, q, experienceOnly)
			})
			if e != nil || s.d.Assertions != s.publishedStore {
				return e
			}
			// These records were just fully qualified in this very view.
			// Read their exact state before giving up the snapshot. Legacy
			// imports still go through the original checked writer path.
			refs, refsReady, e = workspaceRankedReferences(r, candidates)
			return e
		}
		if s.d.Assertions != s.publishedStore {
			err = s.readAssertions(ctx, s.d.Assertions, rank)
		} else {
			err = s.publishPrepared(ctx, func(r *assertions.Reader) ([]byte, error) { return nil, rank(r) }, func([]byte) error { return nil })
		}
	}
	if err != nil {
		return out, err
	}
	if !refsReady {
		refs, err = s.capture(ctx, scene, candidates, false)
		if err != nil {
			return out, err
		}
	}
	byID := make(map[string]*Object, len(candidates))
	for _, record := range candidates {
		byID[text(record, "id")] = record
	}
	c := commitments.Context{SceneID: q.SceneID}
	currentPlans := func(ctx context.Context, read func(*commitments.ReadService) error) error {
		if s.d.Assertions == s.publishedStore {
			// Only the pure Episodes GET plans projection. Legacy capture
			// has finished above; rebuild and runtime exposure stay unchanged.
			if experienceOnly && !maintain {
				ctx = recovery.WithWorkspaceRepin(ctx)
			}
			return s.readCurrentPlans(ctx, read)
		}
		return s.d.Commitments.ReadCurrent(ctx, s.d.Assertions, s.d.CommitmentsEnabled, s.d.Authority, read)
	}
	err = currentPlans(ctx, func(read *commitments.ReadService) error {
		resolver, err := memoryworkspace.NewResolver(read, s.d.Authority.DateParser)
		if err != nil {
			return err
		}
		ids := make([]string, len(refs))
		for i, ref := range refs {
			ids[i] = ref.ID
		}
		read.PrimeWorkspaceAssertions(ids)
		assertionItems := make([]any, 0, len(refs))
		workingRefs := make([]workingset.Reference, 0, len(refs))
		for _, ref := range refs {
			wr := workingset.Reference{Kind: "assertion", ID: ref.ID, Version: float64(ref.Version), DeletionEpoch: float64(ref.DeletionEpoch)}
			snapshot, err := resolver.AssertionSnapshot(c, wr)
			if err != nil {
				return err
			}
			if snapshot != nil && deepEqual(value(snapshot, "record"), byID[ref.ID]) {
				assertionItems = append(assertionItems, snapshot)
				workingRefs = append(workingRefs, wr)
			}
		}
		asCoverage, planCoverage := "complete", "complete"
		if limited || len(assertionItems) != len(candidates) {
			asCoverage = "limited"
		}
		planItems := []any{}
		if allowPlans {
			plans, err := read.List(c, commitments.ReadOptions{PersonID: q.PersonID, Lifecycle: lifecycle})
			if err != nil {
				return err
			}
			planCoverage = text(plans, "coverage")
			planItems = epArr(value(plans, "items"))
			for _, plan := range planItems {
				v := object(plan)
				ref := object(value(v, "ref"))
				mutation, _ := value(v, "mutationVersion").(float64)
				workingRefs = append(workingRefs, workingset.Reference{Kind: "commitment", ID: text(ref, "id"), Version: episodeNumber(ref, "version"), DeletionEpoch: episodeNumber(ref, "deletionEpoch"), MutationVersion: &mutation})
			}
		}
		if experienceOnly && !maintain {
			out.assertions, out.plans = assertionItems, planItems
			out.assertionsCoverage, out.plansCoverage = asCoverage, planCoverage
			return nil
		}
		snapshots, err := resolver.Resolve(workingset.Context{SceneID: q.SceneID}, workingRefs)
		if err != nil {
			return err
		}
		out.selections = make([]workingset.Selection, 0, len(snapshots))
		for _, snapshot := range snapshots {
			out.selections = append(out.selections, snapshot.Selection())
		}
		out.assertions, out.plans = assertionItems, planItems
		out.assertionsCoverage, out.plansCoverage = asCoverage, planCoverage
		return nil
	})
	return out, err
}

// workspaceRankedReferences only consumes the trusted ranking output while
// its exact read is active. The later plan resolver and response gate still
// revalidate reference state, complete record equality and current proof.
func workspaceRankedReferences(r *assertions.Reader, candidates []*Object) ([]Reference, bool, error) {
	ids := make([]string, len(candidates))
	for i, record := range candidates {
		ids[i] = text(record, "id")
	}
	states, batchErr := r.AdminStates(ids)
	out := make([]Reference, 0, len(ids))
	for i, id := range ids {
		var state assertions.State
		if batchErr == nil {
			state = states[i]
		} else {
			// A legacy row may have ended the original scan before a
			// later corrupt value. Preserve that order on a batch error.
			var err error
			state, err = r.State(id)
			if err != nil {
				return nil, false, err
			}
		}
		if state.Deleted {
			continue
		}
		if state.Version == 0 && state.DeletionEpoch == 0 {
			return nil, false, nil
		}
		if state.Version > 0 {
			out = append(out, Reference{ID: id, Version: state.Version, DeletionEpoch: state.DeletionEpoch})
		}
	}
	if batchErr != nil {
		// No legacy cutoff explained the error. Do not hide a failed
		// SQL operation even if every subsequent scalar read succeeded.
		return nil, false, batchErr
	}
	return out, true, nil
}

func (s *Service) refreshWorkspaceMetadata(ctx context.Context, sceneID string, selections []workingset.Selection) error {
	if len(selections) == 0 {
		return nil
	}
	scope := workingset.Context{SceneID: sceneID}
	if s.d.Assertions == s.publishedStore {
		var needed bool
		err := s.publishWorkspace(ctx, func(ws *workingset.Service) ([]byte, error) {
			var err error
			needed, err = ws.NeedsRefresh(ctx, scope, selections)
			return nil, err
		}, func([]byte) error { return nil })
		if err != nil || !needed {
			return err
		}
	}
	if _, err := s.d.WorkingSet.Enqueue(ctx, scope, selections); err != nil {
		return err
	}
	_, err := s.d.WorkingSet.Drain(ctx, scope, 40)
	return err
}

func episodeCandidates(records []*Object, q EpisodesQuery, experienceOnly bool) []*Object {
	out := records[:0]
	for _, record := range records {
		if workspaceRecordMatches(record, q, experienceOnly) {
			out = append(out, record)
		}
	}
	return out
}

func workspaceRecordMatches(record *Object, q EpisodesQuery, experienceOnly bool) bool {
	scope := object(value(record, "scope"))
	return (!experienceOnly || text(record, "kind") == "experience") && !truthy(value(record, "internalUse")) &&
		text(scope, "kind") == "scene" && text(scope, "sceneId") == q.SceneID &&
		(q.PersonID == "" || text(scope, "personId") == q.PersonID)
}

func episodeNumber(o *Object, name string) float64 { n, _ := value(o, name).(float64); return n }

func resolveEpisodeEntries(c commitments.Context, read *commitments.ReadService, resolver *memoryworkspace.Resolver, refs *Object) (*Object, error) {
	assertions, plans := []any{}, []any{}
	requested := epArr(value(refs, "assertions"))
	ids := make([]string, len(requested))
	for i, raw := range requested {
		ids[i] = text(object(raw), "id")
	}
	read.PrimeWorkspaceAssertions(ids)
	for _, raw := range requested {
		ref := object(raw)
		current, err := resolver.AssertionSnapshot(c, workingset.Reference{Kind: "assertion", ID: text(ref, "id"), Version: episodeNumber(ref, "version"), DeletionEpoch: episodeNumber(ref, "deletionEpoch")})
		if err != nil {
			return nil, err
		}
		if current != nil {
			assertions = append(assertions, current)
		}
	}
	for _, raw := range epArr(value(refs, "commitments")) {
		ref := object(raw)
		current, err := read.Current(c, commitments.Reference{ID: text(ref, "id"), Version: episodeNumber(ref, "version"), DeletionEpoch: episodeNumber(ref, "deletionEpoch")})
		if err != nil {
			return nil, err
		}
		if current != nil && value(current, "mutationVersion") == value(ref, "mutationVersion") {
			plans = append(plans, current)
		}
	}
	return epObj("assertions", assertions, "commitments", plans), nil
}

func projectAdminEpisodes(page *Object, enabled bool) ([]byte, error) {
	items := epArr(value(page, "items"))
	out := make([]any, 0, len(items))
	for _, raw := range items {
		entry := object(raw)
		if text(entry, "kind") == "reported_experience" {
			record, err := projectWorkspaceRecord(object(value(entry, "record")))
			if err != nil {
				return nil, err
			}
			out = append(out, epObj("kind", "reported_experience", "record", record, "time", value(entry, "time")))
			continue
		}
		view := projectWorkspacePlan(object(value(entry, "view")))
		out = append(out, epObj("kind", "shared_plan_declaration", "view", view, "completionBasis", value(entry, "completionBasis")))
	}
	return jsjson.Marshal(epObj("enabled", enabled, "interpretation", value(page, "interpretation"),
		"sourceBodyCoverage", value(page, "sourceBodyCoverage"),
		"coverage", episodeFields(object(value(page, "coverage")), "status", "returned", "omittedEntries"), "items", out))
}

func projectWorkspaceRecord(r *Object) (*Object, error) {
	if !validEpisodeID(value(r, "id")) {
		return nil, experienceview.ErrInvalid
	}
	record := episodeFields(r, "id", "content", "kind", "status", "learnedAt")
	for _, key := range []string{"epistemicKind", "occurredAt", "validFrom", "validUntil"} {
		if v, present := r.Get(key); present {
			if _, ok := v.(string); !ok {
				return nil, experienceview.ErrInvalid
			}
			_ = record.Set(key, v)
		}
	}
	sources := []any{}
	for _, rawSource := range epArr(value(r, "sources")) {
		source := object(rawSource)
		scene, message, sender := value(source, "sceneId"), value(source, "messageId"), value(source, "senderId")
		if !validEpisodeID(scene) || !validEpisodeID(message) || !validEpisodeID(sender) {
			return nil, experienceview.ErrInvalid
		}
		sources = append(sources, epObj("sceneId", scene, "messageId", message, "senderId", sender))
	}
	_ = record.Set("sources", sources)
	return record, nil
}

func projectWorkspacePlan(p *Object) *Object {
	view := episodeFields(p, "terms", "recordedAt", "confirmation", "lifecycle", "qualification", "sourceBodyCoverage",
		"confirmedParticipantIds", "missingParticipantIds", "completedParticipantIds", "cancelledParticipantIds")
	_ = view.Set("sourceMessageIds", episodePlanSources(p))
	return view
}

func validEpisodeID(v any) bool {
	id, ok := v.(string)
	if !ok {
		return false
	}
	n, err := jsjson.CodePointCount(id)
	return err == nil && n >= 1 && n <= 512
}

func episodeFields(source *Object, keys ...string) *Object {
	out := new(Object)
	for _, key := range keys {
		if v, found := source.Get(key); found {
			_ = out.Set(key, v)
		}
	}
	return out
}

func episodePlanSources(plan *Object) []any {
	seen := map[string]bool{}
	ids := []any{}
	add := func(evidence []any) {
		for _, item := range evidence {
			for _, proof := range epArr(epGet(item, "proofs")) {
				for _, source := range epArr(epGet(proof, "sources")) {
					id := text(object(source), "messageId")
					if !seen[id] {
						seen[id] = true
						ids = append(ids, id)
					}
				}
			}
		}
	}
	add(epArr(value(plan, "evidence")))
	for _, group := range epArr(value(plan, "requiredProposalGroups")) {
		add(epArr(group))
	}
	return ids
}
