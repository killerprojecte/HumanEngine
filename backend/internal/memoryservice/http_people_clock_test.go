package memoryservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

func TestPeopleDirectoryValidityCrossing(t *testing.T) {
	boundary := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for _, field := range []string{"validUntil", "validFrom"} {
		t.Run(field, func(t *testing.T) {
			admin, _, other := peopleFenceFixture(t, 1, fmt.Sprintf(`,"%s":"2099-01-01T00:00:00.000Z"`, field))
			now := boundary - 1
			admin.memory.d.Authority.NowMillis = func() int64 { return now }
			before, after := 1, 0
			if field == "validFrom" {
				before, after = 0, 1
			}
			passes, offers, got, err := observePeopleFence(t, admin, other, func() { now = boundary }, before)
			exposureMust(t, err)
			var fresh int
			_, err = admin.PublishPeople(t.Context(), &PeopleQuery{SceneID: "s"}, func(status int, b []byte) error { fresh = peopleFenceCount(t, b); return nil })
			exposureMust(t, err)
			if passes > 2 || offers != 1 || got != after || fresh != after {
				t.Fatalf("at boundary: passes=%d offers=%d published=%d fresh=%d want=%d", passes, offers, got, fresh, after)
			}
		})
	}
}

func TestPeopleDirectorySQLiteClockCrossing(t *testing.T) {
	admin, f, other := peopleFenceFixture(t, 1, "")
	// A row which is invisible at SQL selection has no Go-level comparison to record.
	var boundary string
	exposureMust(t, f.main.QueryRow("SELECT strftime('%Y-%m-%dT%H:%M:%fZ','now','+0.3 seconds')").Scan(&boundary))
	_, err := f.main.Exec("UPDATE memories SET value=json_set(value,'$.validFrom',?) WHERE id='leaf-1'", boundary)
	exposureMust(t, err)
	date, e := time.Parse(time.RFC3339Nano, boundary)
	exposureMust(t, e)
	admin.memory.d.Authority.NowMillis = func() int64 { return date.UnixMilli() + 1 }
	passes, offers, got, err := observePeopleFence(t, admin, other, func() {
		time.Sleep(time.Until(date) + 10*time.Millisecond)
		var reached bool
		exposureMust(t, f.main.QueryRow("SELECT julianday('now')>=julianday(?)", boundary).Scan(&reached))
		if !reached {
			t.Fatal("clock did not advance")
		}
	}, 0)
	exposureMust(t, err)
	var fresh int
	_, err = admin.PublishPeople(t.Context(), &PeopleQuery{SceneID: "s"}, func(status int, b []byte) error { fresh = peopleFenceCount(t, b); return nil })
	exposureMust(t, err)
	if passes > 2 || offers != 1 || got != 1 || fresh != 1 {
		t.Fatalf("SQLite boundary: passes=%d offers=%d published=%d fresh=%d", passes, offers, got, fresh)
	}
}

// A future parent outside the profile key is not covered by the SQLite
// candidate visibility check. Test both the directory and paged profiles.
func TestPeopleClockProfileAndAlternativeParent(t *testing.T) {
	boundary := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for _, kind := range []string{"alternate", "alternate-page", "rollback", "stable", "expiry", "unknown", "dynamic"} {
		t.Run(kind, func(t *testing.T) {
			admin, f, other := peopleFenceFixture(t, 1, `,"validFrom":"2100-01-01T00:00:00.000Z"`)
			_, err := admin.memory.Create(t.Context(), parseObject(t, `{"scope":{"kind":"scene","sceneId":"s"},"kind":"fact","content":"Future alternative","sources":[],"validFrom":"2099-01-01T00:00:00.000Z"}`))
			exposureMust(t, err)
			_, err = f.main.Exec(`UPDATE memory_supports SET value=(SELECT json_group_array(json_object(
'sources',json_array(json_object('sceneId','s','messageId',id,'senderId','p')),
'parents',json_array(id),'parentReferences',json_array(json_object('id',id,'version',version,'deletionEpoch',deletion_epoch)))
ORDER BY json_extract(m.value,'$.validFrom') DESC)
FROM memories m JOIN memory_assertion_state ON assertion_id=m.id
WHERE json_extract(m.value,'$.validFrom') IS NOT NULL AND deleted=0)
WHERE memory_id='leaf-1'`)
			exposureMust(t, err)
			now, after := boundary-1, boundary
			wantFirst, want, passes := 0, 1, 2
			switch kind {
			case "rollback":
				now, after = after, now
				wantFirst, want = 1, 0
			case "stable":
				after = now
				want, passes = 0, 1
			case "expiry":
				_, err = f.main.Exec(`UPDATE memories SET value=json_set(value,'$.validUntil','2099-01-01T00:00:00.001Z') WHERE id='leaf-1'`)
				exposureMust(t, err)
				now, after = boundary, boundary+1
				wantFirst, want = 1, 0
			case "unknown", "dynamic":
				stamp := "not-a-date"
				if kind == "dynamic" {
					stamp = "now"
				}
				_, err = f.main.Exec(`UPDATE memories SET value=json_set(value,'$.validUntil',?) WHERE id='leaf-1'`, stamp)
				exposureMust(t, err)
				want = 0
			}
			admin.memory.d.Authority.NowMillis = func() int64 { return now }
			if kind != "alternate-page" {
				n, offers, got, err := observePeopleFence(t, admin, other, func() { now = after }, wantFirst)
				exposureMust(t, err)
				if n != passes || offers != 1 || got != want {
					t.Fatal(n, offers, got)
				}
				return
			}
			assertPeoplePageClock(t, admin, other, func() { now = after }, wantFirst, want)
		})
	}
}

func assertPeoplePageClock(t *testing.T, admin *AdminRead, other *sql.DB, change func(), first, last int) {
	t.Helper()
	var passes, offers int
	check := func(b []byte, want int) {
		var body struct {
			Total             int
			Records, Timeline []json.RawMessage
		}
		exposureMust(t, json.Unmarshal(b, &body))
		if body.Total != want || len(body.Records) != want || len(body.Timeline) != want {
			t.Fatal(string(b))
		}
	}
	publish := admin.prepared
	defer func() { admin.prepared = publish }()
	admin.prepared = func(ctx context.Context, read func(*assertions.Reader) ([]byte, error), emit func([]byte) error) error {
		return publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			passes++
			b, e := read(r)
			if e != nil {
				return nil, e
			}
			if peopleFenceHeld(t, other) != (passes == 2) {
				t.Fatal("unexpected reservation")
			}
			if passes == 1 {
				check(b, first)
				change()
			}
			return b, nil
		}, emit)
	}
	q := &PeopleQuery{SceneID: "s", PersonID: "p", Limit: 10, Page: 1}
	_, err := admin.PublishPeople(t.Context(), q, func(status int, b []byte) error {
		offers++
		if status != 200 || !peopleFenceHeld(t, other) {
			t.Fatal(status)
		}
		check(b, last)
		return nil
	})
	exposureMust(t, err)
	if passes != 2 || offers != 1 || peopleFenceHeld(t, other) {
		t.Fatal(passes, offers)
	}
}

func TestPeopleClockSecondCrossingFailsClosed(t *testing.T) {
	admin, _, other := peopleFenceFixture(t, 1, `,"validUntil":"2099-01-01T00:00:00.000Z"`)
	boundary := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	now := boundary - 1
	admin.memory.d.Authority.NowMillis = func() int64 { return now }
	publish := admin.prepared
	defer func() { admin.prepared = publish }()
	admin.prepared = func(ctx context.Context, read func(*assertions.Reader) ([]byte, error), emit func([]byte) error) error {
		return publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			b, e := read(r)
			if peopleFenceHeld(t, other) {
				now = boundary - 1
			}
			return b, e
		}, emit)
	}
	passes, offers, _, err := observePeopleFence(t, admin, other, func() { now = boundary }, 1)
	if err == nil || !strings.Contains(err.Error(), "recovery_publication_clock_changed") || passes != 2 || offers != 0 {
		t.Fatal(passes, offers, err)
	}
}

// Noncanonical dates don't enter the static indexes. A legitimate SQLite
// offset timestamp must still prevent publication if it crosses during the
// final, already fenced re-projection.
func TestPeopleClockLegacyCrossingAtFinal(t *testing.T) {
	admin, f, other := peopleFenceFixture(t, 1, "")
	var boundary string
	exposureMust(t, f.main.QueryRow("SELECT strftime('%Y-%m-%dT%H:%M:%f+00:00','now','+0.5 seconds')").Scan(&boundary))
	_, err := f.main.Exec("UPDATE memories SET value=json_set(value,'$.validFrom',?) WHERE id='leaf-1'", boundary)
	exposureMust(t, err)
	date, e := time.Parse(time.RFC3339Nano, boundary)
	exposureMust(t, e)
	admin.memory.d.Authority.NowMillis = func() int64 { return date.UnixMilli() + 1 }
	publish := admin.prepared
	admin.prepared = func(ctx context.Context, read func(*assertions.Reader) ([]byte, error), emit func([]byte) error) error {
		return publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			b, e := read(r)
			if peopleFenceHeld(t, other) {
				if e != nil || peopleFenceCount(t, b) != 0 {
					t.Fatal(e, "missed the controlled SQL window")
				}
				time.Sleep(time.Until(date) + 10*time.Millisecond)
				var reached bool
				exposureMust(t, f.main.QueryRow("SELECT julianday('now')>=julianday(?)", boundary).Scan(&reached))
				if !reached {
					t.Fatal("SQLite clock did not advance")
				}
			}
			return b, e
		}, emit)
	}
	passes, offers, _, err := observePeopleFence(t, admin, other, func() {}, 0)
	if err == nil || !strings.Contains(err.Error(), "recovery_publication_clock_changed") || passes != 2 || offers != 0 {
		t.Fatal(passes, offers, err)
	}
	admin.prepared = publish
	var fresh int
	_, err = admin.PublishPeople(t.Context(), &PeopleQuery{SceneID: "s"}, func(status int, b []byte) error { fresh = peopleFenceCount(t, b); return nil })
	exposureMust(t, err)
	if fresh != 1 {
		t.Fatal(fresh)
	}
}

func TestPeopleExplicitNullDoesNotForceClockReprojection(t *testing.T) {
	admin, f, other := peopleFenceFixture(t, 1, "")
	_, err := f.main.Exec("UPDATE memories SET value=json_set(value,'$.validFrom',NULL,'$.validUntil',NULL) WHERE id='leaf-1'")
	exposureMust(t, err)
	passes, offers, count, err := observePeopleFence(t, admin, other, func() {}, 1)
	exposureMust(t, err)
	if passes != 1 || offers != 1 || count != 1 {
		t.Fatalf("explicit null must have no SQL or Go time edge: passes=%d offers=%d count=%d", passes, offers, count)
	}
}
