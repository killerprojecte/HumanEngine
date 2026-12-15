//go:build humanengine_icu && cgo

package app

import (
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAdminPageLabelsUseOnlyVisibleCurrentScenePeople(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, scene := range []string{"a", "b", "sim"} {
		kind := "group"
		if scene == "sim" {
			kind = "simulation"
		}
		exec("INSERT INTO scenes(id,value) VALUES(?,json_object('id',?,'kind',?))", scene, scene, kind)
	}
	add := func(scene, person, id, status, validFrom string) {
		exec(`INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value) VALUES(?,?,?,?,?,json_object('id',?, 'content',?, 'learnedAt','2026-01-02T00:00:00.000Z','scope',json_object('kind','scene','sceneId',?,'personId',?),'confidence',1,'origin','manual','status',?,'kind','fact','validFrom',?,'sources',json_array()))`, id, "scene:"+scene, person, id, id, id, id, scene, person, status, validFrom)
		exec("INSERT OR IGNORE INTO config(key,value) VALUES(?,json_object('senderDisplayName',?,'senderPlatformId','PRIVATE'))", "identity:"+scene+":"+person, " "+scene+"-"+person+"\n")
	}
	old := "2020-01-01"
	add("a", "shared", "offpage", "active", old)
	add("a", "other", "other", "active", old)
	add("a", "shared", "visible-inactive", "invalidated", old)
	// The only current witness is older than the positive probe window.
	// These private newer rows must not hide the last current witness or
	// authorize its name after that witness disappears.
	add("a", "shared", "a-shadow-1", "invalidated", old)
	add("a", "shared", "a-shadow-2", "invalidated", old)
	add("a", "shared", "a-shadow-3", "active", "2099-01-01")
	add("a", "shared", "a-shadow-4", "invalidated", old)
	add("b", "shared", "visible-other", "active", old)
	add("b", "shared", "visible-duplicate", "active", old)
	add("b", "future", "visible-future", "active", "2099-01-01")
	add("b", "past", "visible-past", "invalidated", old)
	add("sim", "shared", "visible-sim", "active", old)
	const path = "/api/memories/page?q=visible"
	unlabelled := appRequest(t, app, "GET", path, nil)
	if field(unlabelled, "personLabels") != nil {
		t.Fatal("changed default response")
	}
	check := func(want map[string]string) {
		t.Helper()
		labels := field(appRequest(t, app, "GET", path+"&labels=page", nil), "personLabels").([]any)
		got := map[string]string{}
		for _, label := range labels {
			if field(label, "personId") != "shared" || field(label, "senderPlatformId") != nil {
				t.Fatal("unexpected person label projection")
			}
			got[field(label, "sceneId").(string)] = field(label, "displayName").(string)
		}
		if len(labels) != len(want) || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	check(map[string]string{"a": "a-shared", "b": "b-shared"})
	exec("DELETE FROM memories WHERE id='offpage'")
	check(map[string]string{"b": "b-shared"})
	exec("UPDATE config SET value='{' WHERE key='identity:b:shared'")
	check(map[string]string{})
	for query, want := range map[string]int{"page": 401, "bad": 400, "page&labels=page": 400} {
		req := httptest.NewRequest("GET", path+"&labels="+query, nil)
		if want != 401 {
			req.Header.Set("Authorization", "Bearer synthetic-token")
		}
		res := httptest.NewRecorder()
		app.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s got %d want %d", query, res.Code, want)
		}
	}
}
