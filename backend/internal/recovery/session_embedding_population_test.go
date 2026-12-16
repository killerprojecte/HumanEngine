package recovery

import (
	"strconv"
	"testing"
)

// Exercise upgrades with historical malformed roots, current/superseded
// assertions and the JS truthiness cases. An index must never make a corrupt
// row invisible to support refresh or prevent an independent row repair.
func TestEmbeddingPopulationUpgrade(t *testing.T) {
	f := newWriterFixture(t)
	if _, err := f.main.Exec(memoryStorageDDL); err != nil {
		t.Fatal(err)
	}
	const manual = `{"status":"active","origin":"manual"`
	const verified = `{"status":"active","origin":"learned","lineageStatus":"verified"`
	cases := []struct {
		value        string
		count, proof bool
	}{
		{"malformed", false, true},
		{"null", false, true},
		{"[]", false, true},
		{manual + "}", true, false},
		{manual + `,"internalUse":false}`, true, false},
		{manual + `,"internalUse":0}`, true, false},
		{manual + `,"internalUse":""}`, true, false},
		{manual + `,"internalUse":"0"}`, false, false},
		{manual + `,"internalUse":true}`, false, false},
		{manual + `,"internalUse":{}}`, false, false},
		{manual + `,"lineageStatus":"quarantined"}`, false, false},
		{verified + "}", true, true},
		{verified + `,"internalUse":true}`, false, true},
		{`{"status":"disputed","lineageStatus":"verified"}`, true, true},
		{`{"status":"superseded","lineageStatus":"verified"}`, false, false},
		{`{"status":"active","origin":"learned","lineageStatus":"unverified"}`, false, false},
	}
	for i, c := range cases {
		id := strconv.Itoa(i)
		if _, err := f.main.Exec("INSERT INTO memories VALUES(?,'scene:s',NULL,'fixture',?,?)", id, id, c.value); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := f.authority.WithWriteSession(t.Context(), f.main, func(ws *WriteSession) error { return ws.EnsureIndexPopulation() }); err != nil {
			t.Fatal(err)
		}
	}
	check := func(predicate string, want func(int) bool) {
		rows, err := f.main.Query("SELECT id FROM memories INDEXED BY memory_embedding_population WHERE " + predicate)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := map[int]bool{}
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			seen[id] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for i, c := range cases {
			if seen[i] != want(i) {
				t.Fatalf("wrong classification %q: got %v", c.value, seen[i])
			}
		}
	}
	check(IndexableAfterRefresh, func(i int) bool { return cases[i].count })
	check(SupportRefreshCandidates, func(i int) bool { return cases[i].proof })
	if _, err := f.main.Exec("UPDATE memories SET value=? WHERE id='0'", manual+"}"); err != nil {
		t.Fatal(err)
	}
	cases[0].count, cases[0].proof = true, false
	check(IndexableAfterRefresh, func(i int) bool { return cases[i].count })
	check(SupportRefreshCandidates, func(i int) bool { return cases[i].proof })
}
