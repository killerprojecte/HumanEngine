package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAdminDefaultPageStableAuthorizedPresentation(t *testing.T) {
	a, db := memoryDeleteApplication(t, "synthetic-token")
	scene := json.RawMessage(`{"id":"sparse","adapterId":"fixture","accountId":"fixture","platformSceneId":"sparse","kind":"group","name":"Fixture","learningEnabled":true,"participationEnabled":false,"proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`)
	appRequest(t, a, "PUT", "/api/scenes/sparse", scene)
	insert := func(id, raw string) {
		t.Helper()
		if _, err := db.Exec("INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value) VALUES(?,'scene:sparse','person','fixture',?,?)", id, id, raw); err != nil {
			t.Fatal(err)
		}
	}
	insert("canonical", `{"id":"canonical","scope":{"kind":"scene","sceneId":"sparse","personId":"person"},"content":"内容 👩🏽‍💻","kind":"fact","origin":"manual","status":"active","sources":[],"learnedAt":"2026-01-02","ext":{"array":[{},1,1e999,{"u":"\ud800"}]}}`)
	insert("duplicate", `{"id":"old","id":"duplicate","scope":{"kind":"scene","sceneId":"wrong","sceneId":"sparse","personId":"person"},"learnedAt":"2026-01-02","content":"one","content":"two","kind":"fact","origin":"manual","status":"inactive","sources":[]}`)
	insert("unicode", `{"id":"unicode","scope":{"kind":"scene","sceneId":"sparse","personId":"person"},"learnedAt":"2026-01-02","content":"\u2028\udc00\u0000","kind":"fact","origin":"manual","status":"active","sources":[]}`)
	insert("hidden", `{"id":"hidden","internalUse":{"flag":0},"content":"not returned"}`)
	insert("repeated-flag", `{"id":"repeated-flag","internalUse":true,"internalUse":false,"learnedAt":"2026-02-01","scope":{"kind":"scene","sceneId":"sparse","personId":"person"},"content":"visible","kind":"fact","origin":"manual","status":"active","sources":[]}`)
	if _, err := db.Exec(`INSERT INTO config(key,value) VALUES('identity:sparse:person','{"senderDisplayName":"中文名"}')`); err != nil {
		t.Fatal(err)
	}
	get := func(uri string) (int, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, uri, nil)
		req.Header.Set("Authorization", "Bearer synthetic-token")
		out := httptest.NewRecorder()
		a.ServeHTTP(out, req)
		return out.Code, out.Body.Bytes()
	}
	const route = "/api/memories/page?scene=all&limit=2"
	for _, tc := range []struct {
		suffix       string
		page, labels int
		ids          []string
	}{
		{"", 1, 0, []string{"repeated-flag", "unicode"}},
		{"&labels=page", 1, 1, []string{"repeated-flag", "unicode"}},
		{"&page=2&labels=page", 2, 1, []string{"duplicate", "canonical"}},
		{"&page=100&locale=fr&labels=page", 2, 1, []string{"duplicate", "canonical"}},
	} {
		status, body := get(route + tc.suffix)
		var out struct {
			Items []struct {
				ID, Content string
				Revision    *struct{ Version, DeletionEpoch int }
			}
			Total, Matched, Page, Limit int
			PersonIDs                   []string
			PersonLabels                []struct{ SceneID, PersonID, DisplayName string }
		}
		if status != 200 || json.Unmarshal(body, &out) != nil {
			t.Fatalf("%d %s", status, body)
		}
		var ids []string
		for _, item := range out.Items {
			ids = append(ids, item.ID)
			if item.Revision == nil || item.Revision.Version != 0 || item.Revision.DeletionEpoch != 0 {
				t.Fatalf("wrong revision for %s: %+v", item.ID, item.Revision)
			}
			if item.ID == "duplicate" && item.Content != "two" {
				t.Fatal("duplicate JSON key did not retain its final value")
			}
		}
		if out.Total != 4 || out.Matched != 4 || out.Page != tc.page || out.Limit != 2 || len(out.PersonIDs) != 0 || len(out.PersonLabels) != tc.labels || !reflect.DeepEqual(ids, tc.ids) {
			t.Fatalf("unexpected page for %s: %s", tc.suffix, body)
		}
		if len(out.PersonLabels) != 0 {
			l := out.PersonLabels[0]
			if l.SceneID != "sparse" || l.PersonID != "person" || l.DisplayName != "中文名" {
				t.Fatalf("wrong label: %+v", l)
			}
		}
	}
	insert("no-date", `{"id":"no-date","content":"invalid off-page record"}`)
	if status, _ := get(route); status == 200 {
		t.Fatal("ignored invalid off-page timestamp")
	}
}
