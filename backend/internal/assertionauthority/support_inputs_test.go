package assertionauthority

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

// Hide the concrete Reader from AnalyzeSupported to use the original, unbatched
// implementation as an oracle, including the exact number of readiness checks.
type individualSupportReads struct{ readPort }
type analysisStatement struct{ *sql.Stmt }

func (s analysisStatement) Query(a ...any) (assertions.Rows, error) { return s.Stmt.Query(a...) }

func TestSupportAnalysisUsesOnlyCurrentRawInputs(t *testing.T) {
	f := scopedSetup(t)
	tx, e := f.main.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := tx.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO memories VALUES('a','scene:s',NULL,'a','a','{"id":"a","scope":{"kind":"scene","sceneId":"s"},"status":"active"}');
 INSERT INTO memory_assertion_state VALUES('a',1,0,0);
 INSERT INTO memory_assertion_revisions(assertion_id,version,scope_key,value)
 VALUES('a',1,'scene:s','{"assertionId":"a","version":1,"record":{"id":"a","scope":{"kind":"scene","sceneId":"s"},"status":"active","sources":[{"sceneId":"s","messageId":"ancestor"}]}}')`)
	records := make([]*Object, supportChunkSize+3)
	for i := range records {
		id := fmt.Sprintf("item-%d", i)
		raw := `{"id":"` + id + `","scope":{"kind":"scene","sceneId":"s"},"status":"active","lineageStatus":"verified"}`
		records[i] = parseObject(t, raw)
		exec("INSERT INTO memories VALUES(?, 'scene:s',NULL,?,?,?)", id, id, id, raw)
		// Deliberately include duplicate keys, legacy parent links and a reference
		// that does not establish domain-current eligibility. This is support only.
		proof := `[{"sources":[],"sources":[{"sceneId":"s","messageId":"` + id + `","eventRef":{"version":-1}}],"parents":["a"]`
		if i != 0 {
			proof += `,"parentReferences":[{"id":"a","version":1,"deletionEpoch":0}]`
		}
		exec("INSERT INTO memory_supports VALUES(?,?)", id, proof+`}]`)
	}
	var ready, failAt, batches int
	var failBatch string
	stop := errors.New("readiness_stop")
	reader, e := assertions.BorrowReadScope(func() error { return nil }, func() error {
		ready++
		if ready == failAt {
			return stop
		}
		return nil
	}, func(q string, args ...any) (assertions.Rows, error) {
		if len(args) > 2 && (strings.Contains(q, "memory_supports") || strings.Contains(q, "recall_tombstones")) {
			batches++
			if failBatch != "" && strings.Contains(q, failBatch) {
				return nil, errors.New("speculative_sql_failure")
			}
		}
		return tx.Query(q, args...)
	}, func(q string) (assertions.PreparedRead, error) {
		s, e := tx.Prepare(q)
		return analysisStatement{s}, e
	})
	if e != nil {
		t.Fatal(e)
	}
	e = reader.WithSupportReadStatements(func(r *assertions.Reader) error {
		a, e := New(r, testOptions(t))
		if e != nil {
			return e
		}
		oracle := *a
		oracle.read = individualSupportReads{a.read}
		compare := func(wantErr string) []bool {
			t.Helper()
			ready = 0
			want, we := oracle.AnalyzeSupported(records)
			calls := ready
			ready, batches = 0, 0
			got, ge := a.AnalyzeSupported(records)
			if batches == 0 || ready != calls || fmt.Sprint(ge) != fmt.Sprint(we) || !reflect.DeepEqual(got, want) {
				t.Fatalf("batches=%d checks=%d/%d optimized=%v,%v baseline=%v,%v", batches, ready, calls, got, ge, want, we)
			}
			if (wantErr == "" && ge != nil) || (wantErr != "" && (ge == nil || !strings.Contains(ge.Error(), wantErr) || got != nil)) {
				t.Fatalf("got %v, %v; want %q", got, ge, wantErr)
			}
			return got
		}
		for i, v := range compare("") {
			if !v {
				t.Fatalf("unexpected unsupported %d", i)
			}
		}
		if batches != 4 {
			t.Fatalf("want proof+recall per page, got %d batches", batches)
		}
		for _, failAt = range []int{1, 2, 4, 6, 7, 9} {
			compare(stop.Error())
		}
		failAt = 0
		for _, failBatch = range []string{"memory_supports", "recall_tombstones"} {
			compare("")
		}
		failBatch = ""
		var original string
		if e := tx.QueryRow("SELECT value FROM memory_supports WHERE memory_id='item-1'").Scan(&original); e != nil {
			t.Fatal(e)
		}
		exec("UPDATE memory_supports SET value=? WHERE memory_id='item-1'", `[{"sources":[{"sceneId":"s","messageId":"\ud800"}]}]`)
		exec("INSERT INTO recall_tombstones VALUES('s','�','now')")
		if got := compare(""); got[1] {
			t.Fatal("lone surrogate did not use SQLite binding")
		}
		exec("DELETE FROM recall_tombstones; UPDATE memory_supports SET value=? WHERE memory_id='item-1'", original)
		exec("INSERT INTO recall_tombstones VALUES('s','item-1','now'),('other','item-2','now')")
		if got := compare(""); got[1] || !got[2] {
			t.Fatal("wrong scene or stale recall")
		}
		exec("DELETE FROM recall_tombstones; INSERT INTO recall_tombstones VALUES('s','ancestor','now')")
		if got := compare(""); !got[0] || got[1] || got[len(got)-1] {
			t.Fatal("stale ancestor or lost legacy link")
		}
		exec("DELETE FROM recall_tombstones; UPDATE memory_assertion_state SET deletion_epoch=1")
		if got := compare(""); !got[0] || got[1] {
			t.Fatal("stale deletion epoch")
		}
		exec("UPDATE memory_assertion_state SET deletion_epoch=0; UPDATE memory_assertion_revisions SET value='{'")
		if got := compare(""); !got[0] || got[1] {
			t.Fatal("malformed revision accepted")
		}
		exec("UPDATE memory_supports SET value='{}' WHERE memory_id='item-1'; UPDATE memory_supports SET value='{' WHERE memory_id='item-2'")
		compare("assertion_supports_array_required")
		failAt = 1
		compare(stop.Error())
		failAt = 0
		exec("UPDATE memory_supports SET value='[]' WHERE memory_id='item-1'")
		if _, err := r.Proofs("item-2"); err == nil {
			t.Fatal("malformed fixture")
		} else {
			compare(err.Error())
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}
