package assertions

import (
	"database/sql"
	"testing"
)

func TestPeopleClockLegacyDatesAndScope(t *testing.T) {
	f := newFixture(t)
	for _, sample := range []struct {
		id, raw string
		unknown bool
	}{
		{"absent", `{}`, false},
		{"future", `{"validFrom":"2099-01-01T00:00:00.000Z","validUntil":"2100-01-01T00:00:00.000Z"}`, false},
		{"relative", `{"validFrom":"now","validUntil":"localtime"}`, true},
		{"numeric", `{"validFrom":2460001.25,"validUntil":0}`, true},
		{"null", `{"validFrom":null,"validUntil":null}`, false},
		{"bad-day", `{"validFrom":"2099-99-99T00:00:00.000Z","validUntil":"bad"}`, true},
		{"malformed", "not JSON", true},
	} {
		t.Run(sample.id, func(t *testing.T) {
			key := "scene:" + sample.id
			if _, err := f.main.Exec("INSERT INTO memories VALUES(?,?,'p','synthetic',?,?)", sample.id, key, sample.id, sample.raw); err != nil {
				t.Fatal(err)
			}
			var at float64
			var uf, uu bool
			var from, until, legacyFrom, legacyUntil sql.NullFloat64
			if err := f.main.QueryRow(peopleEdgesSQL, key, "").Scan(&at, &uf, &from, &legacyFrom, &uu, &until, &legacyUntil); err != nil {
				t.Fatal(err)
			}
			if uf != sample.unknown || uu != sample.unknown || (sample.id == "future") != (from.Valid && until.Valid) {
				t.Fatal(uf, uu, from, until)
			}
		})
	}
	if _, err := f.main.Exec("REINDEX memories_people_from; REINDEX memories_people_until; DELETE FROM memories"); err != nil {
		t.Fatal(err)
	}
	clock := &PeopleClock{scene: "s", person: "p", sqlAt: 11, sqlNext: 12, now: func() int64 { return 42 }, goAt: 41}
	if !clock.valid(11, false) || clock.valid(10, false) || clock.valid(12, true) {
		t.Fatal("SQLite interval not half-open")
	}
	for _, q := range []ListRead{{SceneID: "other", PersonID: "p", SceneOnly: true}, {SceneID: "s", PersonID: "q", SceneOnly: true}, {SceneID: "s", PersonID: "p"}, {SceneID: "s", SceneOnly: true, Simulation: true}} {
		if _, _, err := clock.memoryListFrom(q); err == nil {
			t.Fatal("time evidence reused with a different key", q)
		}
	}
}
