package experienceservice

import (
	"reflect"
	"strings"
	"testing"
)

func TestExperienceUseCountUsesScopedIndex(t *testing.T) {
	f := newLiveFixture(t, false)
	mustExec(t, f.main, `WITH RECURSIVE seq(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM seq WHERE n<11999)
	INSERT INTO memory_experience_uses(root,scene,policy,value)
	SELECT 'u'||n,'unrelated','policy-'||(n%40),
	json_object('turnId',n,'policyRef',json_object('id','other','version',1),'kind','exposed') FROM seq;
	INSERT INTO memory_experience_uses(root,scene,policy,value) VALUES
	('a','scene','wanted','{"turnId":"x","policyRef":{"id":"wanted","version":1},"kind":"exposed"}'),
	('b','scene','wanted','{"turnId":"x","policyRef":{"id":"wanted","version":1},"kind":"exposed"}'),
	('c','scene','wanted','{"turnId":"x","policyRef":{"id":"wanted","version":2},"kind":"exposed"}'),
	('d','scene','wanted','{"turnId":"x","policyRef":{"id":"wanted","version":2},"kind":"applied"}'),
	('e','unrelated','wanted','{"turnId":"y","policyRef":{"id":"wanted","version":1},"kind":"declined"}'),
	('f','scene','different','{"turnId":"z","policyRef":{"id":"different","version":1},"kind":"declined"}');`)
	check := func() map[string]int64 {
		t.Helper()
		rows, err := f.main.QueryContext(t.Context(), adminUseCountsSQL, "scene", "wanted")
		if err != nil {
			t.Fatal(err)
		}
		return collectUseCounts(rows)
	}
	rows, err := f.main.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+adminUseCountsSQL, "scene", "wanted")
	if err != nil {
		t.Fatal(err)
	}
	usesIndex := false
	for rows.Next() {
		var a, b, c int
		var detail string
		if err = rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		usesIndex = usesIndex || strings.Contains(detail, "memory_experience_uses_scene_policy")
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !usesIndex {
		t.Fatal("policy counts still scan unrelated usage rows")
	}
	indexed := check()
	mustExec(t, f.main, "DROP INDEX memory_experience_uses_scene_policy")
	if scanned := check(); !reflect.DeepEqual(indexed, scanned) {
		t.Fatalf("indexed=%v scanned=%v", indexed, scanned)
	}
	if !reflect.DeepEqual(indexed, map[string]int64{"exposed": 2, "applied": 1, "declined": 0}) {
		t.Fatalf("wrong count %v", indexed)
	}
}
