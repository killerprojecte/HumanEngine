package memoryservice

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsstring"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryread"
	"github.com/killerprojecte/HumanEngine/backend/internal/topiccollation"
)

type AdminPageQuery struct {
	PageLabels                             bool
	Page                                   int64
	Limit                                  int
	Scene, Person, Kind, Status, Q, Locale string
}

// PublishPage keeps the legacy eager record presentation and its errors. Only
// response selection is paged. A nil query denotes invalid source query input.
func (a *AdminRead) PublishPage(ctx context.Context, q *AdminPageQuery, emit func(bool, []byte) error) (bool, error) {
	var locale *topiccollation.RequestedLocale
	var localeErr error
	if q != nil {
		locale, localeErr = topiccollation.NewRequested(q.Locale)
		if locale != nil {
			defer locale.Close()
		}
	}
	invalid := q == nil || errors.Is(localeErr, topiccollation.ErrLocale)
	return a.publishBody(ctx, func(r *assertions.Reader) ([]byte, error) {
		if invalid {
			return []byte(`{"error":"Invalid request"}`), nil
		}
		if localeErr != nil {
			return nil, localeErr
		}
		if q.Scene == "all" && q.Kind == "all" && q.Status == "all" &&
			jsstring.Trim(q.Q) == "" && jsstring.Trim(q.Person) == "" {
			return a.adminTypedPage(r, *q, locale)
		}
		records, err := adminRecords(r)
		if err != nil {
			return nil, err
		}
		return a.adminPage(r, records, *q, locale)
	}, func(body []byte) error { return emit(invalid, body) })
}

func (a *AdminRead) adminPage(r *assertions.Reader, records []any, q AdminPageQuery, locale *topiccollation.RequestedLocale) ([]byte, error) {
	scene, scoped := strings.CutPrefix(q.Scene, "scene:")
	if !scoped {
		scene = ""
	}
	person := jsstring.Trim(q.Person)
	search, err := locale.Lower(jsstring.Trim(q.Q))
	if err != nil {
		return nil, err
	}
	facets := []any{}
	people := map[string]struct{}{}
	type match struct {
		record *Object
		key    []byte
	}
	matching := make([]match, 0, len(records))
	for _, entry := range records {
		record := entry.(*Object)
		scope := value(record, "scope")
		if scope == nil && q.Scene != "all" {
			return nil, errors.New("memory_admin_scope_required")
		}
		properties, _ := scope.(*Object)
		kind, recordScene, recordPerson := value(properties, "kind"), value(properties, "sceneId"), value(properties, "personId")
		sameScene := kind == "scene" && recordScene == scene
		if scene != "" && sameScene && truthy(recordPerson) {
			id, ok := recordPerson.(string)
			if !ok {
				return nil, errors.New("memory_admin_person_required")
			}
			if _, exists := people[id]; !exists {
				people[id] = struct{}{}
				facets = append(facets, id)
			}
		}
		if q.Scene != "all" && !(q.Scene == "public" && kind == "sharedPublicKnowledge") && !sameScene ||
			person != "" && (scene == "" || !sameScene || recordPerson != person) ||
			q.Kind != "all" && value(record, "kind") != q.Kind ||
			q.Status != "all" && value(record, "status") != q.Status {
			continue
		}
		if search != "" {
			content, ok := value(record, "content").(string)
			if !ok {
				return nil, errors.New("memory_admin_content_required")
			}
			lower, err := locale.Lower(content)
			if err != nil {
				return nil, err
			}
			if !strings.Contains(lower, search) {
				continue
			}
		}
		matching = append(matching, match{record: record})
	}
	if len(matching) > 1 {
		for i := range matching {
			at, ok := value(matching[i].record, "learnedAt").(string)
			if !ok {
				return nil, errors.New("memory_admin_learned_at_required")
			}
			matching[i].key, err = locale.SortKey(at)
			if err != nil {
				return nil, err
			}
		}
		slices.SortStableFunc(matching, func(a, b match) int { return bytes.Compare(b.key, a.key) })
	}
	count := len(matching)
	pages := count / q.Limit
	if count%q.Limit != 0 {
		pages++
	}
	page := int(min(q.Page, int64(max(1, pages))))
	start := (page - 1) * q.Limit
	items := make([]any, 0, min(q.Limit, count-start))
	for _, selected := range matching[start:min(start+q.Limit, count)] {
		items = append(items, selected.record)
	}
	return a.finishAdminPage(r, q, records, items, facets, len(records), count, page)
}

func (a *AdminRead) finishAdminPage(r *assertions.Reader, q AdminPageQuery, records, items, facets []any, total, count, page int) ([]byte, error) {
	result, _ := jsjson.NewObject(
		jsjson.Member{Key: "items", Value: items},
		jsjson.Member{Key: "total", Value: float64(total)},
		jsjson.Member{Key: "matched", Value: float64(count)},
		jsjson.Member{Key: "page", Value: float64(page)},
		jsjson.Member{Key: "limit", Value: float64(q.Limit)},
		jsjson.Member{Key: "personIds", Value: facets},
	)
	if q.PageLabels {
		labels, err := a.pageLabels(r, records, items)
		if err != nil {
			return nil, err
		}
		_ = result.Set("personLabels", labels)
	}
	return jsjson.Marshal(result)
}

// pageLabels qualifies only visible (scene, person) pairs under the same
// publication as the page. A current record elsewhere on another page can
// authorize the name on an inactive row, but never across scenes.
func (a *AdminRead) pageLabels(r *assertions.Reader, records, items []any) ([]any, error) {
	type scenePeople struct {
		wanted map[string]bool
		ids    []string
		probe  []string
		probed map[string]int
	}
	groups := map[string]*scenePeople{}
	scenes := []string{}
	for _, item := range items {
		scope := object(value(item.(*Object), "scope"))
		scene, person := text(scope, "sceneId"), text(scope, "personId")
		if text(scope, "kind") != "scene" || scene == "" || person == "" {
			continue
		}
		if groups[scene] == nil {
			groups[scene] = &scenePeople{wanted: map[string]bool{}, probed: map[string]int{}}
			scenes = append(scenes, scene)
		}
		groups[scene].wanted[person] = true
	}
	labels := []any{}
	if len(scenes) == 0 {
		return labels, nil
	}
	for _, row := range records {
		record := row.(*Object)
		scope := object(value(record, "scope"))
		group := groups[text(scope, "sceneId")]
		person := text(scope, "personId")
		if group != nil && text(scope, "kind") == "scene" && group.wanted[person] {
			id := text(record, "id")
			group.ids = append(group.ids, id)
			// adminRecords and List share newest-row-first storage order.
			// A few witnesses are sufficient only if every person is proven.
			if group.probed[person] < 4 {
				group.probed[person]++
				group.probe = append(group.probe, id)
			}
		}
	}
	read, err := memoryread.New(r, a.memory.d.Authority)
	if err != nil {
		return nil, err
	}
	for _, scene := range scenes {
		real, err := realPeopleScene(r, scene)
		if err != nil {
			return nil, err
		}
		if !real {
			continue
		}
		group := groups[scene]
		input := memoryread.Input{SceneID: scene, SceneOnly: true, IDs: group.probe}
		visible, err := read.List(input)
		if err != nil {
			return nil, err
		}
		if len(group.probe) != len(group.ids) {
			proven := make(map[string]bool, len(group.wanted))
			for _, row := range visible {
				person := text(peopleScope(row, scene), "personId")
				if group.wanted[person] {
					proven[person] = true
				}
			}
			if len(proven) != len(group.wanted) {
				input.IDs = group.ids
				visible, err = read.List(input)
				if err != nil {
					return nil, err
				}
			}
		}
		names := peopleNames{r, scene, map[string]string{}}
		for _, row := range visible {
			person := text(peopleScope(row, scene), "personId")
			if !group.wanted[person] {
				continue
			}
			delete(group.wanted, person)
			label := personObject("sceneId", scene, "personId", person)
			// A corrupt presentation hint cannot hide an administration row.
			if err := names.set(label, "displayName", person); err == nil && text(label, "displayName") != "" {
				labels = append(labels, label)
			}
		}
	}
	return labels, nil
}
