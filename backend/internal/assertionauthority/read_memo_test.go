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

func TestPinnedLookupMemoDiesWithPreparedViewAndRechecksRecall(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(publisher)
	if err != nil {
		t.Fatal(err)
	}
	source := parseObject(t, `{"sceneId":"s","messageId":"snapshot-proof","senderId":"p"}`)
	calls, offers := 0, 0
	var escaped *Authority
	err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		calls++
		a, err := New(r, testOptions(t))
		if err != nil {
			return nil, err
		}
		if _, ok := a.read.(*snapshotReads); !ok {
			t.Fatal("read transaction memo not installed")
		}
		switch calls {
		case 1:
			escaped = a
			ok, err := a.DomainSourceCurrent(source)
			requireBool(t, ok, err, true)
			if _, err := f.main.ExecContext(ctx, "INSERT INTO recall_tombstones VALUES('s','snapshot-proof','2026-12-12')"); err != nil {
				return nil, err
			}
			ok, err = a.DomainSourceCurrent(source)
			requireBool(t, ok, err, true) // old SQL snapshot remains internally consistent
			return []byte("old"), nil
		case 2:
			ok, err := a.DomainSourceCurrent(source)
			requireBool(t, ok, err, false)
			return []byte("new"), nil
		default:
			t.Fatal("unbounded replan")
			return nil, nil
		}
	}, func(body []byte) error {
		offers++
		if string(body) != "new" {
			t.Fatalf("stale evidence escaped: %q", body)
		}
		return nil
	})
	if err != nil || calls != 2 || offers != 1 || escaped == nil {
		t.Fatalf("calls=%d offers=%d escaped=%v error=%v", calls, offers, escaped != nil, err)
	}
	if ok, err := escaped.DomainSourceCurrent(source); ok || !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("expired snapshot memo still available: %v %v", ok, err)
	}
}

func TestDirectoryProofBatchFencesRecallWithoutAuthorizingRawInput(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	leaf := parseObject(t, `{"id":"leaf","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","lineageStatus":"verified","sources":[]}`)
	quarantined := parseObject(t, `{"id":"bad","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","lineageStatus":"quarantined","sources":[]}`)
	if _, err := f.main.ExecContext(ctx, `INSERT INTO memories VALUES
	 ('leaf','scene:s','p','f','leaf','{}'),('bad','scene:s','p','f','bad','{}');
	 INSERT INTO memory_supports VALUES('leaf','[{"parents":[],"sources":[{"sceneId":"s","messageId":"proof-1","senderId":"p"}]}]'),('bad','null')`); err != nil {
		t.Fatal(err)
	}
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(publisher)
	if err != nil {
		t.Fatal(err)
	}
	calls, emits := 0, 0
	err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		calls++
		a, err := New(r, testOptions(t))
		if err != nil {
			return nil, err
		}
		a.PrimeDirectoryProofs([]string{"leaf", "bad", "absent", "leaf"})
		ok, err := a.Supported(quarantined)
		requireBool(t, ok, err, false) // malformed but never accessed by authority
		if _, err := a.visibilityProofs("bad"); err == nil || err.Error() != "assertion_supports_array_required" {
			t.Fatal("batch changed malformed proof semantics", err)
		}
		if absent, err := a.visibilityProofs("absent"); err != nil || len(absent) != 0 {
			t.Fatal("absent proof", absent, err)
		}
		ok, err = a.Supported(leaf)
		requireBool(t, ok, err, calls == 1)
		ok, err = a.CurrentApplicable(leaf)
		requireBool(t, ok, err, calls == 1)
		if calls == 1 {
			if _, e := f.main.ExecContext(ctx, "INSERT INTO recall_tombstones VALUES('s','proof-1','2026-12-12')"); e != nil {
				return nil, e
			}
			return []byte("obsolete"), nil
		}
		return []byte("current"), nil
	}, func(body []byte) error {
		emits++
		if string(body) != "current" {
			t.Fatalf("old approval sent: %q", body)
		}
		return nil
	})
	if err != nil || calls != 2 || emits != 1 {
		t.Fatalf("calls=%d emits=%d: %v", calls, emits, err)
	}
}

type countedSnapshotEvents struct {
	sourcePort
	currentCalls int
}

func (c *countedSnapshotEvents) Current(ref sourceevents.Ref, id sourceevents.Identity) (sourceevents.Eligibility, error) {
	c.currentCalls++
	return c.sourcePort.Current(ref, id)
}

func TestPinnedCurrentQualificationChecksEachRegisteredProofSourceOnce(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	identity := sourceevents.Identity{SceneID: "s", AdapterID: "adapter", AccountID: "account", MessageID: "registered-leaf", SenderID: "p"}
	first, err := f.events.Observe(ctx, sourceevents.Change{Kind: "ingress", Identity: identity, BodyHash: strings.Repeat("1", 64)})
	if err != nil || first.Ref == nil {
		t.Fatalf("registered source: %+v %v", first, err)
	}
	source := parseObject(t, `{"sceneId":"s","messageId":"registered-leaf","senderId":"p"}`)
	_ = source.Set("eventRef", first.Ref.Value())
	proof := parseObject(t, `{"parents":[],"sources":[]}`)
	_ = proof.Set("sources", []any{source})
	raw, err := jsjson.Stringify([]any{proof})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.main.ExecContext(ctx, `INSERT INTO memories VALUES('registered','scene:s','p','f','registered','{}');
		INSERT INTO memory_supports VALUES('registered',?)`, raw); err != nil {
		t.Fatal(err)
	}
	leaf := parseObject(t, `{"id":"registered","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","lineageStatus":"verified","sources":[]}`)
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(publisher)
	if err != nil {
		t.Fatal(err)
	}
	reads, offers := 0, 0
	err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		reads++
		a, err := New(r, testOptions(t))
		if err != nil {
			return nil, err
		}
		a.PrimeDirectoryProofs([]string{"registered"})
		c := &countedSnapshotEvents{sourcePort: a.events}
		a.events = c
		available, err := a.CurrentApplicable(leaf)
		requireBool(t, available, err, reads == 1)
		if c.currentCalls != 1 {
			t.Errorf("authoritative checks for the same registered proof source: got %d, want 1", c.currentCalls)
		}
		if !available {
			return []byte("withdrawn"), nil
		}
		change, err := f.events.Observe(ctx, sourceevents.Change{Kind: "edit", Identity: identity,
			BodyHash: strings.Repeat("2", 64), EditID: "registered-edit", Order: sourceevents.Order{Kind: "platform_sequence", Sequence: 1}})
		if err != nil || change.Ref == nil || *change.Ref == *first.Ref {
			t.Fatalf("source edit: %+v %v", change, err)
		}
		return []byte("obsolete"), nil
	}, func(body []byte) error {
		offers++
		if string(body) != "withdrawn" {
			t.Errorf("obsolete registered proof was published: %q", body)
		}
		return nil
	})
	if err != nil || reads != 2 || offers != 1 {
		t.Fatalf("reads=%d offers=%d err=%v", reads, offers, err)
	}
}

func TestPinnedSceneAuthorityReturnsSanitizingProofsAndFreshHeads(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	id := sourceevents.Identity{SceneID: "s", AdapterID: "adapter", AccountID: "account", MessageID: "registered", SenderID: "p"}
	event, err := f.events.Observe(ctx, sourceevents.Change{Kind: "ingress", Identity: id, BodyHash: strings.Repeat("1", 64)})
	if err != nil || event.Ref == nil {
		t.Fatalf("source registration: %+v %v", event, err)
	}
	eventJSON, err := jsjson.Stringify(event.Ref.Value())
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.main.ExecContext(ctx, `INSERT INTO memories VALUES('leaf','scene:s','p','f','leaf',
		'{"id":"leaf","scope":{"kind":"scene","sceneId":"s","personId":"p"},"status":"active","lineageStatus":"verified","sources":[]}');
		INSERT INTO memory_assertion_state VALUES('leaf',1,0,0);
		INSERT INTO memory_supports VALUES('leaf',json_array(json_object('parents',json_array(),'sources',json_array(
			json_object('sceneId','s','messageId','registered','senderId','p','eventRef',json(?))))))`, eventJSON)
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.CloseAndWait(ctx)
	publish, err := f.store.BindPreparedRead(publisher)
	if err != nil {
		t.Fatal(err)
	}
	reads, offers := 0, 0
	err = publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		reads++
		a, err := New(r, testOptions(t))
		if err != nil {
			return nil, err
		}
		a.PrimeDirectoryProofs([]string{"leaf", "absent"})
		counted := &countedSnapshotEvents{sourcePort: a.events}
		a.events = counted
		v, err := a.RelationAuthority(Context{SceneID: "s"}, Reference{ID: "leaf", Version: 1})
		if err != nil {
			return nil, err
		}
		if reads == 2 {
			if v != nil || counted.currentCalls != 1 {
				t.Fatal("edited source qualified")
			}
			return []byte("edited"), nil
		}
		// One applicability check, then one pass to produce the exact current
		// proof set for both public fields. No third sanitization traversal.
		if v == nil || len(v.Proofs) != 1 || counted.currentCalls != 2 {
			t.Fatalf("qualification=%+v current checks=%d", v, counted.currentCalls)
		}
		head, err := a.RegisteredSourceHead("s", "registered")
		if err != nil || head == nil {
			t.Fatalf("head: %v %v", head, err)
		}
		_ = object(get(head, "ref")).Set("revision", float64(999))
		next, err := a.RegisteredSourceHead("s", "registered")
		if err != nil || get(get(next, "ref"), "revision") != float64(event.Ref.Revision) {
			t.Fatal("exposed mutable registered head", err)
		}
		change, err := f.events.Observe(ctx, sourceevents.Change{Kind: "edit", Identity: id, BodyHash: strings.Repeat("2", 64),
			EditID: "second", Order: sourceevents.Order{Kind: "platform_sequence", Sequence: 1}})
		if err != nil || change.Ref == nil || *change.Ref == *event.Ref {
			t.Fatalf("source edit: %+v %v", change, err)
		}
		return []byte("obsolete"), nil
	}, func(body []byte) error {
		offers++
		if string(body) != "edited" {
			t.Fatal("obsolete registered assertion published")
		}
		return nil
	})
	if err != nil || reads != 2 || offers != 1 {
		t.Fatalf("reads=%d offers=%d err=%v", reads, offers, err)
	}
}
