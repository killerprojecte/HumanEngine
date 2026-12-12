package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPagedPeopleProfileMatchesLegacyOrderAndCoverage(t *testing.T) {
	a, db := memoryDeleteApplication(t, "synthetic-token")
	appRequest(t, a, "PUT", "/api/scenes/profile", json.RawMessage(`{"id":"profile","adapterId":"fixture","accountId":"fixture","platformSceneId":"profile","kind":"group","name":"Profile","learningEnabled":false,"participationEnabled":false,"proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	if _, err := db.Exec(`WITH RECURSIVE s(n) AS(VALUES(1) UNION ALL SELECT n+1 FROM s WHERE n<260)
	INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
	SELECT printf('p-%03d',n),'scene:profile','fixture-person','fixture',printf('p-%03d',n),
	json_object('id',printf('p-%03d',n),'scope',json_object('kind','scene','sceneId','profile','personId','fixture-person'),
	'importance','medium','confidence',1,'kind','fact','content','fixture','origin','manual','locked',json('false'),'status','active','sources',json_array(),'learnedAt','2025-01-01T00:00:00.000Z') FROM s;`); err != nil {
		t.Fatal(err)
	}
	type body struct {
		Total   int `json:"total"`
		Page    int `json:"page"`
		Limit   int `json:"limit"`
		Records []struct {
			ID              string          `json:"id"`
			SubjectEvidence json.RawMessage `json:"subjectEvidence"`
		} `json:"records"`
		Timeline []struct {
			ID string `json:"memoryId"`
		} `json:"timeline"`
		Coverage string `json:"subjectEvidenceCoverage"`
	}
	get := func(query string, status int) body {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/memory-people/profile?sceneId=profile&personId=fixture-person"+query, nil)
		r.Header.Set("Authorization", "Bearer synthetic-token")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("query %q got %d: %s", query, w.Code, w.Body.String())
		}
		var result body
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	for _, query := range []string{"&page=0", "&limit=101", "&page=2&page=3", "&limit=2.5", "&limit=+2", "&page=9007199254740992"} {
		get(query, 400)
	}
	check := func() {
		legacy := get("", 200)
		if len(legacy.Records) != 260 || legacy.Page != 0 || legacy.Coverage != "limited" {
			t.Fatalf("bad legacy totals: %+v", legacy)
		}
		page := get("&page=2&limit=20", 200)
		if page.Total != 260 || page.Limit != 20 || page.Page != 2 || len(page.Records) != 20 || len(page.Timeline) != 20 || page.Coverage != "limited" {
			t.Fatalf("bad page %+v", page)
		}
		for i, row := range page.Records {
			if row.ID != legacy.Records[i+20].ID || string(row.SubjectEvidence) != string(legacy.Records[i+20].SubjectEvidence) {
				t.Fatalf("record %d not equivalent: %+v", i, row)
			}
			if row.ID != page.Timeline[19-i].ID {
				t.Fatalf("timeline is not the sorted window: %+v", page.Timeline)
			}
		}
		tail := get("&page=9007199254740991", 200)
		if tail.Page != 13 || len(tail.Records) != 20 || tail.Records[19].ID != "p-001" || len(tail.Records[19].SubjectEvidence) != 0 {
			t.Fatalf("invalid clamped page %+v", tail)
		}
	}
	check()
	// Invalid off-page profile content cannot be hidden by the direct page path.
	if _, err := db.Exec(`UPDATE memories SET value=json_remove(value,'$.content') WHERE id='p-001'`); err != nil {
		t.Fatal(err)
	}
	get("", 503)
	get("&page=1&limit=20", 503)
	if _, err := db.Exec(`UPDATE memories SET value=json_set(value,'$.content','fixture') WHERE id='p-001'`); err != nil {
		t.Fatal(err)
	}
	// Activate the evidence path with a candidate lacking required proof.
	// Its position and actor cannot displace genuine current rows.
	if _, err := db.Exec(`INSERT INTO memories SELECT 'unproved',scope_key,person_id,content,'unproved',json_set(value,'$.id','unproved','$.lineageStatus','verified') FROM memories WHERE id='p-260';`); err != nil {
		t.Fatal(err)
	}
	check()
}
