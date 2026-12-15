package memoryservice

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryread"
	"github.com/killerprojecte/HumanEngine/backend/internal/profileidentity"
)

type PeopleQuery struct {
	SceneID, PersonID string
	Page              int64
	Limit             int
}

func realPeopleScene(r *assertions.Reader, sceneID string) (bool, error) {
	scene, err := r.Scene(sceneID)
	kind := text(scene, "kind")
	return kind == "group" || kind == "private", err
}

// refreshRealSceneSupport keeps pending legacy dependency invalidations out
// of ranked reads. The final publication still rechecks scene admission.
func (a *AdminRead) refreshRealSceneSupport(ctx context.Context, scene string) (bool, error) {
	var real bool
	if err := a.memory.readAssertions(ctx, a.memory.d.Assertions, func(r *assertions.Reader) (err error) {
		real, err = realPeopleScene(r, scene)
		return err
	}); err != nil {
		return false, err
	}
	if !real {
		return false, nil
	}
	return true, a.memory.RefreshSupport(ctx)
}

// PublishPeople qualifies records and their proofs in the requested scene.
func (a *AdminRead) PublishPeople(ctx context.Context, q *PeopleQuery, emit func(int, []byte) error) (bool, error) {
	status := http.StatusOK
	if q != nil {
		if _, err := a.refreshRealSceneSupport(ctx, q.SceneID); err != nil {
			return false, err
		}
	}
	started := false
	err := a.prepared(ctx, func(r *assertions.Reader) ([]byte, error) {
		started = true
		status = http.StatusOK
		if q == nil {
			status = http.StatusBadRequest
			return []byte(`{"error":"Invalid request"}`), nil
		}
		real, err := realPeopleScene(r, q.SceneID)
		if err != nil {
			return nil, err
		}
		if !real {
			status = http.StatusNotFound
			return []byte(`{"error":"Scene unavailable"}`), nil
		}

		if err := r.PinPeopleClock(q.SceneID, q.PersonID, a.memory.d.Authority.NowMillis); err != nil {
			return nil, err
		}
		read, err := memoryread.New(r, a.memory.d.Authority)
		if err != nil {
			return nil, err
		}
		input := memoryread.Input{SceneID: q.SceneID, PersonID: q.PersonID, SceneOnly: true}
		names := peopleNames{r, q.SceneID, map[string]string{}}
		compare := a.memory.d.Authority.Compare
		if q.PersonID == "" {
			counts, err := read.ScenePersonCounts(q.SceneID)
			if err != nil {
				return nil, err
			}
			return peopleDirectory(q.SceneID, counts, &names, compare)
		}
		if q.Limit != 0 {
			return readPeopleProfilePage(r, read, *q, input, &names, compare)
		}
		records, evidence, err := readPeopleProfileRecords(read, *q, input, 0)
		if err != nil {
			return nil, err
		}
		return peopleProfile(*q, records, evidence, &names, compare, nil)
	}, func(body []byte) error { return emit(status, body) })
	return started, err
}

type peopleNames struct {
	reader *assertions.Reader
	scene  string
	names  map[string]string
}

func (n *peopleNames) set(o *Object, key, person string) error {
	name, seen := n.names[person]
	if !seen {
		profile, err := n.reader.PersonPresentation(n.scene, person)
		if err != nil {
			return err
		}
		name, _, err = profileidentity.DisplayName(value(object(profile), "senderDisplayName"))
		if err != nil {
			return err
		}
		n.names[person] = name
	}
	if name != "" {
		_ = o.Set(key, name)
	}
	return nil
}

func peopleScope(record *Object, scene string) *Object {
	scope := object(value(record, "scope"))
	if text(scope, "kind") == "scene" && text(scope, "sceneId") == scene {
		return scope
	}
	return nil
}

func peopleDirectory(scene string, counts []assertions.PersonMemoryCount, names *peopleNames, compare func(string, string) (int, error)) ([]byte, error) {
	var orderErr error
	slices.SortStableFunc(counts, func(a, b assertions.PersonMemoryCount) int {
		if orderErr != nil {
			return 0
		}
		order, err := compare(a.PersonID, b.PersonID)
		orderErr = err
		return order
	})
	if orderErr != nil {
		return nil, orderErr
	}
	if err := names.primeDirectory(counts); err != nil {
		return nil, err
	}
	people := make([]any, 0, len(counts))
	for _, v := range counts {
		person := personObject("personId", v.PersonID, "recordCount", float64(v.Count))
		if err := names.set(person, "displayName", v.PersonID); err != nil {
			return nil, err
		}
		people = append(people, person)
	}
	return jsjson.Marshal(personObject("sceneId", scene, "people", people))
}

var errPersonRecord = errors.New("person_memory_record_invalid")

// personFields applies the closed source profile response schema. Stored proof
// properties cannot escape through a field of the wrong shape.
func personFields(from *Object, required, optional []string) (*Object, error) {
	if from == nil {
		return nil, errPersonRecord
	}
	out := personObject()
	for _, key := range required {
		v, _ := from.Get(key)
		if !personFieldValid(key, v) {
			return nil, errPersonRecord
		}
		_ = out.Set(key, v)
	}
	for _, key := range optional {
		if v, exists := from.Get(key); exists && !jsjson.IsUndefined(v) {
			if !personFieldValid(key, v) {
				return nil, errPersonRecord
			}
			_ = out.Set(key, v)
		}
	}
	return out, nil
}

func personFieldValid(key string, v any) bool {
	switch key {
	case "confidence":
		n, ok := v.(float64)
		return ok && !math.IsNaN(n) && !math.IsInf(n, 0)
	case "mentionPartIndex":
		n, ok := v.(float64)
		return ok && n >= 0 && n <= 9007199254740991 && math.Trunc(n) == n
	case "locked":
		_, ok := v.(bool)
		return ok
	case "status":
		return v == "active" || v == "disputed" || v == "superseded" || v == "invalidated"
	case "origin":
		return v == "manual" || v == "learned"
	case "importance":
		return v == "low" || v == "medium" || v == "high"
	case "epistemicKind":
		return v == "explicit" || v == "reported" || v == "observed" || v == "inferred" || v == "hypothesis"
	case "lineageStatus":
		return v == "verified" || v == "unverified" || v == "quarantined"
	case "kind":
		return v == "fact" || v == "claim" || v == "term" || v == "experience" || v == "summary"
	default:
		_, ok := v.(string)
		return ok
	}
}

func personReferences(values []any, names *peopleNames, observations bool) ([]any, error) {
	refs := make([]any, 0, len(values))
	for _, raw := range values {
		source := object(raw)
		var optional []string
		if observations {
			optional = []string{"sentAt", "receivedAt"}
		}
		ref, err := personFields(source, []string{"sceneId", "messageId", "senderId"}, optional)
		if err != nil {
			return nil, err
		}
		if names != nil && text(source, "sceneId") == names.scene {
			if err := names.set(ref, "senderDisplayName", text(source, "senderId")); err != nil {
				return nil, err
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func peopleProfile(q PeopleQuery, visible []*Object, evidence map[*Object][]any, names *peopleNames, compare func(string, string) (int, error), page *peoplePage, visibleWindow ...int) ([]byte, error) {
	records, timeline := []any{}, []any{}
	coverage := "complete"
	for index, entry := range visible {
		scope := peopleScope(entry, q.SceneID)
		if text(scope, "personId") != q.PersonID {
			continue
		}
		record, err := personFields(entry, []string{"id", "kind", "content", "importance", "confidence", "learnedAt", "status", "origin", "locked"}, []string{"observedAt", "validFrom", "epistemicKind", "occurredAt", "validUntil", "supersedesId", "lineageStatus"})
		if err != nil {
			return nil, err
		}
		sources, ok := value(entry, "sources").([]any)
		if !ok {
			return nil, errPersonRecord
		}
		refs, err := personReferences(sources, nil, false)
		if err != nil {
			return nil, err
		}
		_ = record.Set("scope", personObject("kind", "scene", "sceneId", q.SceneID, "personId", q.PersonID))
		_ = record.Set("sources", refs)
		id := text(record, "id")
		if proofs, ok := evidence[entry]; ok {
			evidence, err := peopleEvidence(entry, proofs, names)
			if err != nil {
				return nil, err
			}
			_ = record.Set("subjectEvidence", evidence)
		} else {
			coverage = "limited"
		}
		if len(visibleWindow) == 2 && (index < visibleWindow[0] || index >= visibleWindow[1]) {
			continue
		}
		records = append(records, record)
		item := personObject("memoryId", id, "recordedAt", value(record, "learnedAt"), "status", value(record, "status"), "origin", value(record, "origin"), "sourceCount", float64(len(refs)))
		for _, key := range []string{"observedAt", "validFrom", "occurredAt", "validUntil"} {
			if v := value(record, key); truthy(v) {
				_ = item.Set(key, v)
			}
		}
		timeline = append(timeline, item)
	}
	var err error
	slices.SortStableFunc(timeline, func(aRaw, bRaw any) int {
		a, b := aRaw.(*Object), bRaw.(*Object)
		if err != nil {
			return 0
		}
		var order int
		if left, right := text(a, "recordedAt"), text(b, "recordedAt"); left != right {
			order, err = compare(left, right)
		}
		if err == nil && order == 0 && text(a, "memoryId") != text(b, "memoryId") {
			order, err = compare(text(a, "memoryId"), text(b, "memoryId"))
		}
		return order
	})
	if err != nil {
		return nil, err
	}
	out := personObject("sceneId", q.SceneID, "personId", q.PersonID, "records", records, "timeline", timeline, "subjectEvidenceCoverage", coverage)
	if page != nil {
		_ = out.Set("total", float64(page.total))
		_ = out.Set("page", float64(page.page))
		_ = out.Set("limit", float64(page.limit))
		if page.total > 200 {
			_ = out.Set("subjectEvidenceCoverage", "limited")
		}
	}
	if len(records) != 0 {
		if err := names.set(out, "displayName", q.PersonID); err != nil {
			return nil, err
		}
	}
	return jsjson.Marshal(out)
}

func peopleEvidence(record *Object, current []any, names *peopleNames) (*Object, error) {
	coverage := "complete"
	if len(current) > 40 {
		coverage = "limited"
	}
	witnesses := []any{}
	for _, raw := range current[:min(len(current), 40)] {
		proof := object(raw)
		witness := object(value(proof, "subjectWitness"))
		if witness == nil {
			continue
		}
		view, err := personFields(witness, nil, []string{"personId", "sourceMessageId", "mentionPartIndex"})
		if err != nil {
			return nil, err
		}
		kind := value(witness, "kind")
		if kind != "self" && kind != "mentioned" && kind != "legacy_sender" && kind != "unresolved" {
			return nil, errPersonRecord
		}
		_ = view.Set("kind", kind)
		if id := text(witness, "personId"); id != "" {
			if err := names.set(view, "subjectDisplayName", id); err != nil {
				return nil, err
			}
		}
		sources, _ := value(proof, "sources").([]any)
		observations, _ := value(proof, "sourceObservations").([]any)
		refs, err := personReferences(sources, names, false)
		if err != nil {
			return nil, err
		}
		obs, err := personReferences(observations, nil, true)
		if err != nil {
			return nil, err
		}
		_ = view.Set("sources", refs)
		_ = view.Set("observations", obs)
		witnesses = append(witnesses, view)
	}
	out := personObject("coverage", coverage, "witnesses", witnesses)
	if at, ok := record.Get("observedAt"); ok {
		_ = out.Set("observedAt", at)
	}
	return out, nil
}

func personObject(kv ...any) *Object {
	o := new(Object)
	for i := 0; i < len(kv); i += 2 {
		_ = o.Set(kv[i].(string), kv[i+1])
	}
	return o
}
