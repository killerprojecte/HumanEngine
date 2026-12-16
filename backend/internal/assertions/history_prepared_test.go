package assertions

import (
	"database/sql"
	"errors"
	"testing"
)

// The same two native statements must read both sides of an ordinary append.
// Sharing a compiled statement cannot share a state or a historical result.
func TestScopedHistoryStatementsReadFreshValues(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	counts := map[string]int{}
	var scoped *Reader
	err := f.store.Transaction(ctx, func(s *Store) error {
		if _, e := s.Append(fixtureInput(t, 0)); e != nil {
			return e
		}
		r := s.reader()
		prepare := r.prepare
		r.prepare = func(q string) (preparedRead, error) {
			counts[q]++
			return prepare(q)
		}
		return r.WithSupportReadStatements(func(child *Reader) error {
			scoped = child
			check := func(wantLatest, version int64, content string) {
				t.Helper()
				state, e := child.State("assertion")
				if e != nil || state.Version != wantLatest || state.Deleted || state.DeletionEpoch != 0 {
					t.Fatalf("ordinary state: %+v %v, version want %d", state, e, wantLatest)
				}
				rev, e := child.Revision("assertion", float64(version), "scene:scene")
				if e != nil || get(get(rev, "record"), "content") != content {
					t.Fatalf("ordinary revision %d content=%v error=%v", version, get(get(rev, "record"), "content"), e)
				}
				missing, e := child.Revision("assertion", float64(version), "scene:another")
				if e != nil || missing != nil {
					t.Fatalf("revision scope result=%v error=%v", missing, e)
				}
			}
			check(1, 1, "Synthetic 0")
			if _, e := s.Append(fixtureInput(t, 1)); e != nil {
				return e
			}
			check(2, 2, "Synthetic 1")
			check(2, 1, "Synthetic 0")
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 2 || counts[historyStateSQL] != 1 || counts[historyRevisionSQL] != 1 {
		t.Fatalf("want one native compile for each fixed query: %v", counts)
	}
	if _, e := scoped.Revision("assertion", 1, "scene:scene"); !errors.Is(e, sql.ErrTxDone) {
		t.Fatalf("scoped query escaped its original owner: %v", e)
	}
}

// Runtime exposure shares a borrowed Reader with a deliberately restricted
// native SQL catalog. Scoped history must still use its ordinary exact query.
func TestScopedBorrowedHistoryKeepsNarrowPreparedCatalog(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	err := f.store.Transaction(ctx, func(s *Store) error {
		if _, e := s.Append(fixtureInput(t, 0)); e != nil {
			return e
		}
		owner := s.reader()
		var historyQueries, supportPrepares int
		borrowed, e := BorrowReadScope(owner.check, owner.ready, func(q string, args ...any) (Rows, error) {
			if q == historyStateSQL || q == historyRevisionSQL {
				historyQueries++
			}
			return owner.query(q, args...)
		}, func(q string) (PreparedRead, error) {
			if q != supportRecordSQL && q != supportProofSQL {
				return nil, errors.New("test_runtime_prepared_catalog")
			}
			supportPrepares++
			return owner.prepare(q)
		})
		if e != nil {
			return e
		}
		e = borrowed.WithSupportReadStatements(func(r *Reader) error {
			state, e := r.State("assertion")
			if e != nil || state.Version != 1 {
				t.Fatalf("borrowed State: %+v %v", state, e)
			}
			rev, e := r.Revision("assertion", 1, "scene:scene")
			if e != nil || get(get(rev, "record"), "content") != "Synthetic 0" {
				t.Fatalf("borrowed Revision: %v %v", rev, e)
			}
			_, e = r.Proofs("assertion")
			return e
		})
		if e == nil && (historyQueries != 3 || supportPrepares != 1) {
			t.Fatalf("native catalog calls: ordinary history %d, prepared support %d", historyQueries, supportPrepares)
		}
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
}
