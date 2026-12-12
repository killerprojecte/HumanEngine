package memoryservice

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

type profileParityBody struct {
	Records, Timeline                    []json.RawMessage
	Total, Page, Limit                   int
	DisplayName, SubjectEvidenceCoverage string
}

func readParityProfile(t *testing.T, a *AdminRead, page int64, limit int, fail bool) profileParityBody {
	t.Helper()
	var out profileParityBody
	offered := 0
	_, err := a.PublishPeople(t.Context(), &PeopleQuery{SceneID: "s", PersonID: "p", Page: page, Limit: limit}, func(status int, b []byte) error {
		offered++
		if status != 200 {
			return fmt.Errorf("status %d", status)
		}
		return json.Unmarshal(b, &out)
	})
	if fail {
		if err == nil || offered != 0 {
			t.Fatalf("invalid profile: err=%v offers=%d", err, offered)
		}
	} else if err != nil || offered != 1 {
		t.Fatalf("profile read: err=%v offers=%d", err, offered)
	}
	return out
}

func TestMixedProfileMatchesUnpagedAuthority(t *testing.T) {
	admin, f, _ := peopleFenceFixture(t, 226, "")
	exec := func(sql string) { t.Helper(); _, err := f.main.Exec(sql); exposureMust(t, err) }
	exec(`INSERT INTO config VALUES ('identity:s:p','{"senderDisplayName":" Local name "}'),('identity:foreign:p','{"senderDisplayName":"Other name"}');
 UPDATE memories SET value=json_set(json_remove(value,'$.lineageStatus'),'$.origin','manual','$.observedAt','stale') WHERE person_id='p' AND rowid%3=0;
 DELETE FROM memory_supports WHERE memory_id IN (SELECT id FROM memories WHERE person_id='p' AND rowid%3=0);
 UPDATE memory_supports SET value=json_set(value,'$[0].subjectWitness',json_object('kind','self','personId','p','sourceMessageId',memory_id),
 '$[0].sourceObservations',json_array(json_object('sceneId','s','messageId',memory_id,'senderId','p','receivedAt','2025-01-01T00:00:00.000Z')));
 UPDATE memories SET value=json_set(value,'$.learnedAt',printf('2026-10-%02dT12:00:00.000Z',rowid%27+1)) WHERE person_id='p';
 UPDATE memories SET value=json_set(value,'$.scope.sceneId','foreign') WHERE id='leaf-224';
 UPDATE memories SET value=json_set(value,'$.validUntil','2000-01-01T00:00:00.000Z') WHERE id='leaf-223';
 UPDATE memory_supports SET value=json_insert(value,'$[#]',json_extract(value,'$[0]')) WHERE memory_id='leaf-222';
 INSERT INTO recall_tombstones VALUES ('s','leaf-221','now');`)
	check := func() {
		t.Helper()
		all := readParityProfile(t, admin, 0, 0, false)
		if len(all.Records) != 223 || all.DisplayName != "Local name" || all.SubjectEvidenceCoverage != "limited" {
			t.Fatalf("unexpected oracle: %d %s %s", len(all.Records), all.DisplayName, all.SubjectEvidenceCoverage)
		}
		for _, page := range []int{1, 5, 10, 11, 999} {
			const limit = 20
			got := readParityProfile(t, admin, int64(page), limit, false)
			active := min(page, (len(all.Records)+limit-1)/limit)
			lo := (active - 1) * limit
			records := all.Records[lo:min(lo+limit, len(all.Records))]
			ids := map[string]bool{}
			for _, raw := range records {
				var row struct{ ID string }
				exposureMust(t, json.Unmarshal(raw, &row))
				ids[row.ID] = true
			}
			var timeline []json.RawMessage
			for _, raw := range all.Timeline {
				var row struct{ MemoryID string }
				exposureMust(t, json.Unmarshal(raw, &row))
				if ids[row.MemoryID] {
					timeline = append(timeline, raw)
				}
			}
			if got.Total != len(all.Records) || got.Page != active || got.Limit != limit || got.DisplayName != all.DisplayName || got.SubjectEvidenceCoverage != all.SubjectEvidenceCoverage || !reflect.DeepEqual(records, got.Records) || !reflect.DeepEqual(timeline, got.Timeline) {
				t.Fatalf("page %d disagrees with authorized full projection", page)
			}
		}
	}
	check()
	// A legacy identity mismatch cannot make a row borrow a different proof.
	exec(`UPDATE memories SET value=json_set(value,'$.id','legacy-no-record') WHERE id='leaf-220'`)
	check()
}

func TestMixedProfileRejectsLateInvalidRows(t *testing.T) {
	admin, f, _ := peopleFenceFixture(t, 12, "")
	_, err := f.main.Exec(`UPDATE memories SET value=json_set(json_remove(value,'$.lineageStatus'),'$.origin','manual') WHERE id='leaf-1';
 DELETE FROM memory_supports WHERE memory_id='leaf-1';
 UPDATE memories SET value=json_remove(value,'$.content') WHERE id='leaf-1'`)
	exposureMust(t, err)
	readParityProfile(t, admin, 1, 2, true)
	_, err = f.main.Exec(`UPDATE memories SET value=json_set(value,'$.content','ok') WHERE id='leaf-1';
 INSERT INTO memory_supports VALUES ('leaf-1','not-json')`)
	exposureMust(t, err)
	readParityProfile(t, admin, 1, 2, true)
	_, err = f.main.Exec(`DELETE FROM memory_supports WHERE memory_id='leaf-1';
 UPDATE memory_supports SET value=json_set(value,'$[0].subjectWitness',json_object('kind','malformed')) WHERE memory_id='leaf-2'`)
	exposureMust(t, err)
	readParityProfile(t, admin, 1, 2, true)
}

func TestMixedProfileRechecksConfirmedProofBeforePublication(t *testing.T) {
	for _, change := range []string{"recall", "version", "epoch", "scope"} {
		t.Run(change, func(t *testing.T) {
			admin, f, other := peopleFenceFixture(t, 1, "")
			ctx := t.Context()
			identity := sourceevents.Identity{SceneID: "s", AdapterID: "adapter", AccountID: "account", MessageID: "leaf-1", SenderID: "p"}
			event, err := f.events.Observe(ctx, sourceevents.Change{Kind: "ingress", Identity: identity, BodyHash: strings.Repeat("a", 64)})
			exposureMust(t, err)
			raw, err := jsjson.Stringify(event.Ref.Value())
			exposureMust(t, err)
			_, err = f.main.Exec("UPDATE memory_supports SET value=json_set(value,'$[0].sources[0].eventRef',json(?)) WHERE memory_id='leaf-1'", raw)
			exposureMust(t, err)
			assertPeoplePageClock(t, admin, other, func() {
				var err error
				switch change {
				case "recall":
					err = f.store.Transaction(ctx, func(s *assertions.Store) error { return s.RecallSource("s", "leaf-1") })
				case "version":
					_, err = f.main.Exec("UPDATE memory_assertion_state SET version=version+1")
				case "epoch":
					_, err = f.main.Exec("UPDATE memory_assertion_state SET deletion_epoch=deletion_epoch+1")
				case "scope":
					_, err = f.main.Exec("UPDATE memory_assertion_revisions SET value=json_set(value,'$.record.scope.sceneId','other')")
				}
				exposureMust(t, err)
			}, 1, 0)
		})
	}
}
