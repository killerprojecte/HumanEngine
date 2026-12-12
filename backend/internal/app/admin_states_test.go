//go:build humanengine_icu && cgo

package app

import (
	"net/http/httptest"
	"testing"
)

func TestAdminRevisionBatchRetainsEagerPageErrors(t *testing.T) {
	app, db := memoryDeleteApplication(t, "synthetic-token")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(storageKey, raw string) {
		exec("INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value) VALUES(?,'scene:s',NULL,'synthetic',?,?)", storageKey, storageKey, raw)
	}
	insert("internal", `{"id":"ignored","internalUse":"private"}`)
	insert("storage-a", `{"id":"old","learnedAt":"2025-01-01"}`)
	insert("storage-b", `{"id":"old","id":"real","learnedAt":"2026-01-01"}`)
	insert("storage-c", `{"id":"real","learnedAt":"2026-01-02"}`)
	exec("INSERT INTO memory_assertion_state(assertion_id,version,deletion_epoch,deleted) VALUES('ignored','malformed',0,0),('real',7,3,0)")
	const path = "/api/memories/page"
	rows := field(appRequest(t, app, "GET", path, nil), "items").([]any)
	if len(rows) != 3 {
		t.Fatalf("got %d rows", len(rows))
	}
	for i, row := range rows {
		version, epoch := float64(7), float64(3)
		if i == 2 {
			version, epoch = 0, 0
		}
		rev := field(row, "revision")
		if field(rev, "version") != version || field(rev, "deletionEpoch") != epoch {
			t.Fatalf("incorrect revision at %d", i)
		}
	}
	exec("INSERT INTO memory_assertion_state(assertion_id,version,deletion_epoch,deleted) VALUES('old','malformed',0,0)")
	for _, target := range []string{path + "?limit=1", "/api/memories"} {
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("Authorization", "Bearer synthetic-token")
		response := httptest.NewRecorder()
		app.ServeHTTP(response, req)
		if response.Code != 503 {
			t.Fatalf("ignored invalid off-page state: %s %d", target, response.Code)
		}
	}
}
