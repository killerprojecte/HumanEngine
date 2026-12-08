package app

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestBrowserHistoryPages(t *testing.T) {
	options := applicationOptions(t)
	options.Entries = []string{}
	a, err := Open(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	const scene = "fixture"
	const base = "/api/scenes/fixture/history"
	appRequest(t, a, "PUT", "/api/scenes/fixture", map[string]any{
		"id": scene, "kind": "group", "name": "Fixture", "adapterId": scene,
		"accountId": "bot", "platformSceneId": "group", "participationEnabled": false,
		"learningEnabled": false, "proactiveEnabled": false,
	})
	row := func(i int, origin, sceneID string) *jsjson.Object {
		value, err := jsjson.Parse(fmt.Sprintf(`{"id":"msg-%03d","sceneId":%q,"senderId":"person","origin":%q,"status":"available","receivedAt":"2099-01-01T00:00:00.000Z","sentAt":%q,"parts":[{"type":"text","text":"Synthetic content"}]}`, i, sceneID, origin, time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339)))
		if err != nil {
			t.Fatal(err)
		}
		return value.(*jsjson.Object)
	}
	for i := 1; i <= 65; i++ {
		if _, err := a.Engine.Runtime.Ingest(t.Context(), scene, row(i, "live", scene), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Engine.Runtime.Recall(t.Context(), scene, "msg-007"); err != nil {
		t.Fatal(err)
	}
	get := func(path string) *jsjson.Object {
		return appRequest(t, a, "GET", path, nil).(*jsjson.Object)
	}
	items := func(page *jsjson.Object) []any {
		value, _ := page.Get("items")
		return value.([]any)
	}
	cursor := func(page *jsjson.Object) string {
		value, _ := page.Get("nextCursor")
		id, _ := value.(string)
		return id
	}
	requirePage := func(page *jsjson.Object, from, to int, next string) {
		t.Helper()
		rows := items(page)
		if len(rows) != to-from+1 || cursor(page) != next {
			t.Fatalf("page items=%d next=%q; expected %d and %q", len(rows), cursor(page), to-from+1, next)
		}
		for offset, value := range rows {
			item := value.(*jsjson.Object)
			id, _ := item.Get("id")
			if id != fmt.Sprintf("msg-%03d", from+offset) {
				t.Fatalf("unexpected id %v at %d", id, offset)
			}
			if id == "msg-007" {
				status, _ := item.Get("status")
				parts, _ := item.Get("parts")
				if status != "recalled" || len(parts.([]any)) != 0 {
					t.Fatal("older local page exposed a recalled body")
				}
			}
		}
	}
	path := base + "?source=local"
	page := get(path)
	requirePage(page, 36, 65, "msg-036")
	page = get(path + "&cursor=" + url.QueryEscape(cursor(page)))
	requirePage(page, 6, 35, "msg-006")
	page = get(path + "&cursor=" + url.QueryEscape(cursor(page)))
	requirePage(page, 1, 5, "")
	if rows := items(get(path + "&cursor=unknown")); len(rows) != 0 {
		t.Fatal("an unknown cursor must not replay the newest page")
	}

	a.Engine.Runtime.AddAdapter(scene, &botruntime.Adapter{
		History: func(_ context.Context, _ botruntime.Scene, _ int, done func(*jsjson.Object, error)) {
			t.Error("older request used the newest platform window")
			done(nil, nil)
		},
		HistoryBefore: func(_ context.Context, scope botruntime.Scene, limit int, cursor string, done func(*jsjson.Object, error)) {
			if scope.ID != scene || limit != 30 || cursor != "platform-anchor" {
				t.Errorf("bad platform paging scope %q %d %q", scope.ID, limit, cursor)
			}
			result, _ := jsjson.NewObject(
				jsjson.Member{Key: "items", Value: []any{row(0, "history", scene), row(7, "history", scene), row(8, "history", "other")}},
				jsjson.Member{Key: "coverage", Value: "partial"},
				jsjson.Member{Key: "nextCursor", Value: "next-platform-page"},
			)
			done(result, nil)
		},
	})
	requirePage(get(base+"?source=remote&cursor=platform-anchor"), 0, 0, "next-platform-page")
}
