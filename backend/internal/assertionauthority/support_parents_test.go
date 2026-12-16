package assertionauthority

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

type revisionCountingStatement struct {
	assertions.PreparedRead
	reads *int
}

func (s revisionCountingStatement) Query(args ...any) (assertions.Rows, error) {
	*s.reads++
	return s.PreparedRead.Query(args...)
}

// Each 96-row page sees a different subset of 256 parents. Reusing a
// parent must not change which readiness callback fails or the next
// analysis's view of the parent, epoch, revision or tombstone.
func TestSupportParentsStayInsideOneAnalysis(t *testing.T) {
	f := scopedSetup(t)
	tx, e := f.main.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, e := tx.Exec(q, a...); e != nil {
			t.Fatal(e)
		}
	}
	ids := func(i int) string { return fmt.Sprintf("p%03d", i) }
	const count = 256
	for i := range count {
		id := ids(i)
		body := "{\"id\":\"" + id + "\",\"scope\":{\"kind\":\"scene\",\"sceneId\":\"s\"},\"status\":\"active\",\"origin\":\"manual\",\"sources\":[]}"
		exec("INSERT INTO memories VALUES(?,'scene:s',NULL,?,?,?)", id, id, id, body)
		exec("INSERT INTO memory_assertion_state VALUES(?,1,0,0)", id)
		exec("INSERT INTO memory_assertion_revisions(assertion_id,version,scope_key,value) VALUES(?,1,'scene:s',?)", id, "{\"assertionId\":\""+id+"\",\"version\":1,\"record\":"+body+"}")
	}
	records := make([]*Object, count*2)
	for i := range records {
		id, root := fmt.Sprintf("item%04d", i), ids(i%count)
		body := "{\"id\":\"" + id + "\",\"scope\":{\"kind\":\"scene\",\"sceneId\":\"s\"},\"status\":\"active\",\"lineageStatus\":\"verified\"}"
		records[i] = parseObject(t, body)
		exec("INSERT INTO memories VALUES(?,'scene:s',NULL,?,?,?)", id, id, id, body)
		exec("INSERT INTO memory_supports VALUES(?,?)", id, "[{\"sources\":[{\"sceneId\":\"s\",\"messageId\":\""+id+"\"}],\"parents\":[\""+root+"\"],\"parentReferences\":[{\"id\":\""+root+"\",\"version\":1,\"deletionEpoch\":0}]}]")
	}
	var ready, failAt, revReads int
	stop := errors.New("late_readiness_failure")
	scope, e := assertions.BorrowReadScope(func() error { return nil }, func() error {
		ready++
		if ready == failAt {
			return stop
		}
		return nil
	}, func(q string, args ...any) (assertions.Rows, error) {
		if strings.Contains(q, "FROM memory_assertion_revisions") {
			revReads++
		}
		return tx.Query(q, args...)
	}, func(q string) (assertions.PreparedRead, error) {
		s, e := tx.Prepare(q)
		if e != nil {
			return nil, e
		}
		statement := analysisStatement{s}
		if strings.Contains(q, "FROM memory_assertion_revisions") {
			return revisionCountingStatement{statement, &revReads}, nil
		}
		return statement, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	e = scope.WithSupportReadStatements(func(r *assertions.Reader) error {
		a, e := New(r, testOptions(t))
		if e != nil {
			return e
		}
		check := func() []bool {
			t.Helper()
			ready, revReads = 0, 0
			got, e := a.AnalyzeSupported(records)
			if failAt != 0 {
				if !errors.Is(e, stop) || got != nil || ready != failAt {
					t.Fatalf("ready=%d want=%d err=%v", ready, failAt, e)
				}
				return nil
			}
			if e != nil || len(got) != len(records) {
				t.Fatalf("got %d results: %v", len(got), e)
			}
			return got
		}
		got := check()
		for i, v := range got {
			if !v {
				t.Fatalf("missing %d", i)
			}
		}
		if revReads != count || ready != len(records)*2 {
			t.Fatalf("reads %d readiness %d", revReads, ready)
		}
		failAt = len(records) * 2
		check()
		failAt = 0
		exec("UPDATE memories SET value=json_set(value,'$.scope.sceneId','other') WHERE id='p000'")
		exec("UPDATE memory_assertion_state SET deletion_epoch=1 WHERE assertion_id='p001'")
		exec("UPDATE memory_assertion_revisions SET value='{' WHERE assertion_id='p002'")
		exec("INSERT INTO recall_tombstones VALUES('s','item0003','now')")
		exec("UPDATE memory_assertion_revisions SET value=json_set(value,'$.unused',?) WHERE assertion_id='p004'", strings.Repeat("x", supportParentBytes))
		got = check()
		for i, v := range got {
			if v != (i%count >= 3 && i != 3) {
				t.Fatalf("stale record %d=%v", i, v)
			}
		}
		// Skip the foreign root and stale epoch, refetch the oversize revision.
		if revReads != count-1 {
			t.Fatalf("revision reads %d", revReads)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}
