package memoryread

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestWorkspacePageMatchesFullyQualifiedOrdering(t *testing.T) {
	f := scopedSetup(t)
	put := func(id, person, learned, extra string) {
		t.Helper()
		raw := fmt.Sprintf(`{"id":%q,"scope":{"kind":"scene","sceneId":"s","personId":%q},"origin":"manual","kind":"experience","status":"active","sources":[],"content":"fixture","learnedAt":%q%s}`, id, person, learned, extra)
		if _, err := f.main.Exec("INSERT INTO memories VALUES(?,?,?,?,?,?)", id, "scene:s", person, id, id, raw); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 110 {
		// The newest ranks are not necessarily eligible. They must never
		// consume the visible page limit.
		put(fmt.Sprintf("newest-%03d", i), "unsupported", "2025-12-01", `,"lineageStatus":"verified"`)
	}
	for i := range 31 {
		put(fmt.Sprintf("old-%03d", i), "p", "2024-01-01", "")
	}
	put("recent", "p", "2025-01-01", "")
	put("expired", "p", "2025-08-01", `,"validUntil":"2002-01-01"`)
	put("quarantined", "p", "2025-10-01", `,"lineageStatus":"quarantined"`)
	put("recalled", "recalled", "2025-11-01", `,"lineageStatus":"verified"`)
	if _, err := f.main.Exec(`INSERT INTO memory_supports VALUES('recalled','[{"id":"proof","sources":[{"sceneId":"s","messageId":"m","senderId":"recalled"}],"parents":[]}]'); INSERT INTO recall_tombstones VALUES('s','m','2025-01-01');`); err != nil {
		t.Fatal(err)
	}
	readErr := f.store.Read(t.Context(), func(r *assertions.Reader) error {
		s, err := New(r, testOptions(t))
		if err != nil {
			return err
		}
		input := Input{SceneID: "s", SceneOnly: true, Kind: "experience"}
		full, err := s.List(input)
		if err != nil {
			return err
		}
		str := func(o *assertions.Object, key string) string { v, _ := o.Get(key); return v.(string) }
		slices.SortStableFunc(full, func(a, b *assertions.Object) int {
			if order := strings.Compare(str(b, "learnedAt"), str(a, "learnedAt")); order != 0 {
				return order
			}
			return strings.Compare(str(a, "id"), str(b, "id"))
		})
		for _, limit := range []int{2, 28, 32, 50} {
			page, limited, err := s.WorkspacePage(input, limit, func(*assertions.Object) bool { return true })
			if err != nil {
				return err
			}
			if len(page) != min(limit, len(full)) || limited != (len(full) > limit) {
				t.Fatalf("limit=%d yielded %d records (limited=%t), underlying %d", limit, len(page), limited, len(full))
			}
			for i := range page {
				if str(page[i], "id") != str(full[i], "id") {
					t.Fatalf("page order mismatch at %d", i)
				}
			}
		}
		counts, err := s.ScenePersonCounts("s")
		if err != nil {
			return err
		}
		got := map[string]int{}
		for _, c := range counts {
			got[c.PersonID] = c.Count
		}
		want := map[string]int{}
		for _, r := range full {
			want[scenePerson(r, "s")]++
		}
		if !reflect.DeepEqual(got, want) || got["p"] != 32 || len(got) != 1 {
			t.Fatalf("counts=%v want=%v", got, want)
		}
		return nil
	})
	if readErr != nil {
		t.Fatal(readErr)
	}
}

func TestCanonicalWorkspaceSeeksPastRejectedRows(t *testing.T) {
	f := scopedSetup(t)
	if _, err := f.main.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<120),
	records AS(SELECT printf('00000000-0000-4000-8000-%012d',n) id,n FROM seq)
	INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
	SELECT id,'scene:s','p',id,id,json_object('id',id,'scope',json_object('kind','scene','sceneId','s','personId','p'),
	'kind','experience','origin','manual','status','active','sources',json_array(),
	'lineageStatus',CASE WHEN n<=95 THEN 'verified' ELSE 'unverified' END,'learnedAt','2025-01-01T00:00:00.000Z') FROM records;`); err != nil {
		t.Fatal(err)
	}
	options := testOptions(t)
	options.CanonicalWorkspaceOrder = true
	err := f.store.Read(t.Context(), func(r *assertions.Reader) error {
		s, err := New(r, options)
		if err != nil {
			return err
		}
		input := Input{SceneID: "s", SceneOnly: true, PersonID: "p"}
		legacy, err := r.HasNonCanonicalWorkspaceRanks(input)
		if err != nil || legacy {
			t.Fatalf("unexpected compat path: %t, %v", legacy, err)
		}
		part, limited, err := s.WorkspacePage(input, 20, func(*assertions.Object) bool { return true })
		if err != nil {
			return err
		}
		if len(part) != 20 || !limited {
			t.Fatalf("len=%d limited=%t", len(part), limited)
		}
		for i, o := range part {
			id, _ := o.Get("id")
			if want := fmt.Sprintf("00000000-0000-4000-8000-%012d", 96+i); id != want {
				t.Fatalf("rank=%d id=%v want=%s", i, id, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.main.Exec(`UPDATE memories SET value=json_set(value,'$.learnedAt','legacy-date') WHERE id='00000000-0000-4000-8000-000000000120'`); err != nil {
		t.Fatal(err)
	}
	err = f.store.Read(t.Context(), func(r *assertions.Reader) error {
		legacy, err := r.HasNonCanonicalWorkspaceRanks(Input{SceneID: "s", SceneOnly: true, PersonID: "p"})
		if !legacy || err != nil {
			t.Fatalf("legacy candidate was hidden: %t, %v", legacy, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPinnedWorkspaceRanksDoNotPublishPrefetchedOrWithdrawnRows(t *testing.T) {
	t.Run("canonical", func(t *testing.T) { testPinnedWorkspace(t, false) })
	t.Run("mixed", func(t *testing.T) { testPinnedWorkspace(t, true) })
}

func testPinnedWorkspace(t *testing.T, mixed bool) {
	f := scopedSetup(t)
	ctx := t.Context()
	_, err := f.main.ExecContext(ctx, `WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<64),
	records AS(SELECT printf('00000000-0000-4000-8000-%012d',n) id FROM seq)
	INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
	SELECT id,'scene:s','p',id,id,json_object('id',id,'scope',json_object('kind','scene','sceneId','s','personId','p'),
	'kind','experience','origin','learned','status','active','sources',json_array(),
	'lineageStatus','verified','learnedAt','2025-01-01T00:00:00.000Z') FROM records;
	INSERT INTO memory_supports SELECT id, json_array(json_object('parents',json_array(),'sources',json_array(
	json_object('sceneId','s','messageId','m'||rowid,'senderId','p')))) FROM memories;
	INSERT INTO recall_tombstones SELECT 's','m'||rowid,'2026-01-01' FROM memories WHERE rowid<=31;
	UPDATE memory_supports SET value='null' WHERE memory_id='00000000-0000-4000-8000-000000000036';`)
	if err != nil {
		t.Fatal(err)
	}
	if mixed {
		// An older import must not hide the corrupt proof or revive the
		// revoked row when the optimistic read is retried.
		if _, err := f.main.ExecContext(ctx, `UPDATE memories SET value=json_set(value,'$.learnedAt','2024-01-01')
 WHERE rowid=64`); err != nil {
			t.Fatal(err)
		}
	}
	pub, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(pub)
	if err != nil {
		t.Fatal(err)
	}
	reads, offers := 0, 0
	window := func(r *assertions.Reader, n int) ([]*assertions.Object, bool, error) {
		options := testOptions(t)
		options.CanonicalWorkspaceOrder = true
		s, err := New(r, options)
		if err != nil {
			return nil, false, err
		}
		return s.WorkspacePage(Input{SceneID: "s", SceneOnly: true, Kind: "experience"}, n, func(*assertions.Object) bool { return true })
	}
	err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		reads++
		rows, limited, err := window(r, 2)
		if err != nil || !limited || len(rows) != 2 {
			t.Fatalf("read %d: %d rows limited=%t err=%v", reads, len(rows), limited, err)
		}
		for i, row := range rows {
			if id, _ := row.Get("id"); id != fmt.Sprintf("00000000-0000-4000-8000-%012d", 31+reads+i) {
				t.Fatalf("read %d row %d: %v", reads, i, id)
			}
		}
		if reads == 1 {
			_, err := f.main.ExecContext(ctx, "INSERT INTO recall_tombstones VALUES('s','m32','2026-01-01')")
			return []byte("old"), err
		}
		return []byte("current"), nil
	}, func(body []byte) error {
		offers++
		if string(body) != "current" {
			t.Fatal("stale window")
		}
		return nil
	})
	if err != nil || reads != 2 || offers != 1 {
		t.Fatalf("reads=%d offers=%d err=%v", reads, offers, err)
	}
	err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		_, _, err := window(r, 4)
		return nil, err
	}, func([]byte) error { t.Fatal("published after reaching corrupt proof"); return nil })
	if err == nil || !strings.Contains(err.Error(), "assertion_supports_array_required") {
		t.Fatalf("missing reached error: %v", err)
	}
}
