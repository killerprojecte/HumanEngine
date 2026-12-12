package memoryread

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestWorkspaceRankPlanMatchesFullHeap(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.main.ExecContext(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Same six-column writer as historical imports. The rejected prefix takes
	// multiple seeks. The two extra sizes straddle the sparse-person probe.
	exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<191),
 records AS(SELECT printf('00000000-0000-4000-8000-%012d',n) id,n,
 CASE WHEN n<=128 THEN 'p' WHEN n<=159 THEN 'small' ELSE 'exact' END person FROM seq)
 INSERT INTO memories SELECT id,'scene:s',person,id,id,
 json_object('id',id,'scope',json_object('kind','scene','sceneId','s','personId',person),
 'kind','experience','origin','manual','status','active','sources',json_array(),
 'lineageStatus',CASE WHEN n<=70 THEN 'verified' ELSE 'unverified' END,
 'learnedAt',CASE WHEN n=191 THEN '2026-01-01T00:00:00.000Z' ELSE '2025-01-01T00:00:00.000Z' END)
 FROM records`)
	for _, row := range []struct{ id, at string }{
		{"legacy-before", "2026-02-01"},
		{"00000000-0000-4000-8000-000000000071\u200b", "2025-01-01T00:00:00.000Z"},
		{"legacy-after", "2024-01-01"},
	} {
		exec(`INSERT INTO memories VALUES(?1,'scene:s','p',?1,?1,json_object('id',?1,
 'scope',json_object('kind','scene','sceneId','s','personId','p'),
 'kind','experience','origin','manual','status','active','sources',json_array(),'learnedAt',?2))`, row.id, row.at)
	}
	pub, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.CloseAndWait(ctx)
	input := Input{SceneID: "s", SceneOnly: true, Kind: "experience"}
	check := func(store *assertions.Store, in Input, clock, seek bool, wantRanks int) {
		t.Helper()
		publish, err := store.BindPreparedRead(pub)
		if err != nil {
			t.Fatal(err)
		}
		err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			if clock {
				if err := r.PinPeopleClock("s", "", nil); err != nil {
					return nil, err
				}
			}
			ranks, gotSeek, err := r.WorkspaceRankPlan(in)
			if err != nil {
				return nil, err
			}
			if seek != gotSeek || len(ranks) != wantRanks {
				return nil, fmt.Errorf("input=%+v clock=%t: ranks=%d seek=%t; want %d, %t", in, clock, len(ranks), gotSeek, wantRanks, seek)
			}
			// Model an ICU-equivalent key in the *other* partition. In this case
			// the later rowid, not the canonical ID, must win the tie.
			page := func(plan bool, limit int) ([]string, bool, error) {
				opts := testOptions(t)
				opts.CanonicalWorkspaceOrder = plan
				opts.Compare = func(a, b string) (int, error) {
					return strings.Compare(strings.TrimSuffix(a, "\u200b"), strings.TrimSuffix(b, "\u200b")), nil
				}
				service, err := New(r, opts)
				if err != nil {
					return nil, false, err
				}
				rows, limited, err := service.WorkspacePage(in, limit, func(*assertions.Object) bool { return true })
				if err != nil {
					return nil, false, err
				}
				data := make([]string, len(rows))
				for i, row := range rows {
					data[i], err = jsjson.Stringify(row)
					if err != nil {
						return nil, false, err
					}
				}
				return data, limited, nil
			}
			for _, n := range []int{1, 28, 32, 256} {
				got, limited, err := page(true, n)
				if err != nil {
					return nil, err
				}
				want, truncated, err := page(false, n)
				if err != nil {
					return nil, err
				}
				if limited != truncated || !slices.Equal(got, want) {
					return nil, fmt.Errorf("changed page for %+v limit=%d", in, n)
				}
			}
			return nil, nil
		}, func([]byte) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	check(f.store, input, false, true, 3)
	check(f.store, Input{SceneID: "s", SceneOnly: true, PersonID: "small"}, false, false, 31)
	check(f.store, Input{SceneID: "s", SceneOnly: true, PersonID: "exact"}, false, true, 0)
	check(f.store, Input{SceneID: "s", SceneOnly: true, PersonID: "p"}, false, true, 3)
	check(f.store, Input{SceneID: "s", SceneOnly: true, IDs: []string{"legacy-before", "00000000-0000-4000-8000-000000000191"}}, false, false, 2)
	check(f.store, Input{SceneID: "s", SceneOnly: true, IDs: []string{}}, false, false, 0)
	check(f.store, Input{SceneID: "s"}, false, false, 194)
	check(f.store, input, true, false, 194)
	custom, err := assertions.New(f.main, f.recovery, assertions.Options{AssertReady: func() error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	check(custom, input, false, false, 194)
	// Even a *hidden* canonical row can become eligible without a journal
	// entry. Preserve the single-statement fallback for the whole scene.
	for _, v := range []struct{ field, when string }{
		{"validFrom", "2999-01-01T00:00:00.000Z"}, {"validUntil", "2000-01-01T00:00:00.000Z"}, {"validUntil", "unknown"},
	} {
		exec("UPDATE memories SET value=json_set(value,?,?) WHERE rowid=1", "$."+v.field, v.when)
		check(f.store, input, false, false, 193)
		exec("UPDATE memories SET value=json_remove(value,?) WHERE rowid=1", "$."+v.field)
	}
}

// SQLite GLOB and length(TEXT) stop at embedded NULs. The old partial
// index can contain malformed keys even without a schema change.
func TestWorkspaceMixedRejectsCanonicalPrefixWithNUL(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	pub, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(pub)
	if err != nil {
		t.Fatal(err)
	}
	const a = "00000000-0000-4000-8000-000000000001"
	const b = "00000000-0000-4000-8000-000000000002"
	const before = "2025-01-01T00:00:00.000Z"
	add := func(id, at string) {
		t.Helper()
		_, err := f.main.ExecContext(ctx, `INSERT INTO memories VALUES(?1,'scene:s','p',?1,?1,json_object('id',?1,
 'scope',json_object('kind','scene','sceneId','s','personId','p'),
 'kind','experience','origin','manual','status','active','sources',json_array(),'learnedAt',?2))`, id, at)
		if err != nil {
			t.Fatal(err)
		}
	}
	add(a, before)
	add("legacy", "2024-01-01")
	for _, v := range []struct{ id, at, first string }{{a + "\x00", before, a + "\x00"}, {b, before + "\x00", a}} {
		add(v.id, v.at)
		err := publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			opts := testOptions(t)
			opts.CanonicalWorkspaceOrder = true
			opts.Compare = func(a, b string) (int, error) {
				return strings.Compare(strings.TrimSuffix(a, "\x00"), strings.TrimSuffix(b, "\x00")), nil
			}
			service, err := New(r, opts)
			if err != nil {
				return nil, err
			}
			rows, limited, err := service.WorkspacePage(Input{SceneID: "s", SceneOnly: true}, 1, func(*assertions.Object) bool { return true })
			if err != nil {
				return nil, err
			}
			if !limited || len(rows) != 1 {
				return nil, fmt.Errorf("wrong window size %d %v", len(rows), limited)
			}
			id, _ := rows[0].Get("id")
			if id != v.first {
				return nil, fmt.Errorf("NUL keys: got %q want %q", id, v.first)
			}
			return nil, nil
		}, func([]byte) error { return nil })
		if err != nil {
			t.Error(err)
		}
		if _, err := f.main.ExecContext(ctx, "DELETE FROM memories WHERE id=?", v.id); err != nil {
			t.Fatal(err)
		}
	}
}
