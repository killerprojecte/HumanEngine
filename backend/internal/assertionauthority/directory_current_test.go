package assertionauthority

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

func TestDirectoryCurrentBoundParentsStayInSnapshot(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.main.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO memories VALUES
 ('a','scene:s','p','root','a','{"id":"a","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","origin":"manual","sources":[]}'),
 ('b','scene:s',NULL,'root','b','{"id":"b","scope":{"kind":"scene","sceneId":"s"},"status":"active","origin":"manual","sources":[]}');
 INSERT INTO memory_assertion_state SELECT id,1,0,0 FROM memories;
 INSERT INTO memory_assertion_revisions(assertion_id,version,scope_key,value)
 SELECT id,1,scope_key,json_object('assertionId',id,'version',1,'record',json(value),'supports',json_array()) FROM memories;
 INSERT INTO memories VALUES ('leaf','scene:s','p','child','leaf','{"id":"leaf","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","lineageStatus":"verified","sources":[]}');
 INSERT INTO memory_supports VALUES ('leaf','[{"sources":[{"sceneId":"s","messageId":"msg","senderId":"p"}],"parents":["a","b"],"parentReferences":[{"id":"a","version":1,"deletionEpoch":0},{"id":"b","version":1,"deletionEpoch":0}]}]')`)
	leaf := parseObject(t, `{"id":"leaf","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","lineageStatus":"verified","sources":[]}`)
	wrong := leaf.Clone()
	_ = wrong.Set("scope", parseObject(t, `{"kind":"scene","sceneId":"s","personId":"other"}`))
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(publisher)
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string, want bool, rootCount int) {
		t.Helper()
		var expired *Authority
		err := publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			a, e := New(r, testOptions(t))
			if e != nil {
				return nil, e
			}
			expired = a
			a.PrimeDirectoryProofs([]string{"leaf"})
			for _, record := range []*Object{leaf, wrong, leaf} {
				got, e := a.DirectoryCurrent(record)
				if e != nil {
					return nil, e
				}
				if got != (want && record == leaf) {
					t.Fatalf("%s: got %v, original subject %v", label, got, record == leaf)
				}
			}
			if n := len(a.read.(*snapshotReads).directoryRoots); rootCount >= 0 && n != rootCount {
				t.Fatalf("%s: cached roots=%d, want %d", label, n, rootCount)
			}
			return nil, nil
		}, func([]byte) error { return nil })
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if ok, e := expired.DirectoryCurrent(leaf); ok || !errors.Is(e, sql.ErrTxDone) {
			t.Fatalf("%s: escaped %v %v", label, ok, e)
		}
	}
	check("legacy", true, 2)
	exec(`UPDATE memory_assertion_state SET version=2 WHERE assertion_id='a'`)
	check("parent version", false, 0)
	exec(`UPDATE memory_assertion_state SET version=1,deletion_epoch=1 WHERE assertion_id='a'`)
	check("parent epoch", false, 0)
	exec(`UPDATE memory_assertion_state SET deletion_epoch=0 WHERE assertion_id='a';
 UPDATE memories SET value=json_set(value,'$.scope.sceneId','foreign') WHERE id='a'`)
	check("foreign live", false, 0)
	exec(`UPDATE memories SET value=json_set(value,'$.scope.sceneId','s') WHERE id='a';
 UPDATE memory_assertion_revisions SET value=json_set(value,'$.record.scope.personId','other-owner') WHERE assertion_id='a'`)
	check("foreign retained", false, -1)
	exec(`UPDATE memory_assertion_revisions SET value=json_set(value,'$.record.scope.personId','p') WHERE assertion_id='a';
 UPDATE memories SET value=json_set(value,'$.validFrom','2999-01-01') WHERE id='a'`)
	check("timed", false, 0)
	exec(`UPDATE memories SET value=json_remove(value,'$.validFrom') WHERE id='a'`)
	identity := sourceevents.Identity{SceneID: "s", AdapterID: "adapter", AccountID: "account", MessageID: "msg", SenderID: "p"}
	first, err := f.events.Observe(ctx, sourceevents.Change{Kind: "ingress", Identity: identity, BodyHash: strings.Repeat("1", 64)})
	if err != nil || first.Ref == nil {
		t.Fatal(first, err)
	}
	check("late registration", true, 2)
	ref, err := jsjson.Stringify(first.Ref.Value())
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE memory_supports SET value=json_set(value,'$[0].sources[0].eventRef',json(?))`, ref)
	check("bound", true, 2)
	updated, err := f.events.Observe(ctx, sourceevents.Change{Kind: "edit", Identity: identity, BodyHash: strings.Repeat("2", 64), EditID: "edit", Order: sourceevents.Order{Kind: "platform_sequence", Sequence: 1}})
	if err != nil || updated.Ref == nil {
		t.Fatal(updated, err)
	}
	check("edit", false, 2)
	exec(`INSERT INTO recall_tombstones VALUES('s','msg','2026-10-29');
 UPDATE memories SET value='42' WHERE id='a'`)
	check("recalled before parent", false, 0)
}
