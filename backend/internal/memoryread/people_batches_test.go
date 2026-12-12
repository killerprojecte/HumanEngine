package memoryread

import (
	"errors"
	"slices"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestPersonDirectoryProofBatches(t *testing.T) {
	f := scopedSetup(t)
	ctx := t.Context()
	_, err := f.main.Exec(`
 WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<210)
 INSERT INTO memories SELECT 'm'||i,'scene:s','p','leaf','m'||i,
 json_object('id','m'||i,'scope',json_object('kind','scene','sceneId','s','personId','p'),
 'origin','learned','status','active','lineageStatus','verified','sources',json_array()) FROM seq;
 INSERT INTO memory_supports SELECT id,json_array(json_object('parents',json_array(),'sources',json_array(
 json_object('sceneId','s','messageId',id,'senderId','p')))) FROM memories;
 INSERT INTO recall_tombstones SELECT 's',id,'2026-01-01' FROM memories WHERE rowid IN (1,96,97,192,193,210);
 INSERT INTO memories VALUES
 ('missing','scene:s','p','leaf','missing','{"id":"missing","scope":{"kind":"scene","sceneId":"s","personId":"p"},"origin":"learned","status":"active","lineageStatus":"verified","sources":[]}'),
 ('scoped','scene:s','p','leaf','scoped','{"id":"scoped","scope":{"kind":"scene","sceneId":"other","personId":"p"},"origin":"learned","status":"active","sources":[]}'),
 ('manual','scene:s','p','leaf','manual','{"id":"manual","scope":{"kind":"scene","sceneId":"s","personId":"p"},"origin":"manual","status":"active","sources":[]}'),
 ('legacy','scene:s','old','leaf','legacy','{"id":"legacy","scope":{"kind":"scene","sceneId":"s","personId":"old","personId":"new\ud800"},"origin":"learned","status":"active","sources":[]}');`)
	if err != nil {
		t.Fatal(err)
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
	run := func() error {
		return publish(ctx, func(r *assertions.Reader) ([]byte, error) {
			s, e := New(r, testOptions(t))
			if e != nil {
				return nil, e
			}
			counts, e := s.ScenePersonCounts("s")
			if e != nil {
				if counts != nil {
					t.Fatal("partial counts on failure")
				}
				return nil, e
			}
			want := []assertions.PersonMemoryCount{
				{PersonID: "new" + jsjson.FromUTF16([]uint16{0xd800}), Count: 1, NewestRowID: 214},
				{PersonID: "p", Count: 205, NewestRowID: 213},
			}
			if !slices.Equal(counts, want) {
				t.Fatalf("counts=%+v want=%+v", counts, want)
			}
			return nil, nil
		}, func([]byte) error { return nil })
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	// SQLite accepts JSON5. As before, a malformed root must fail before
	// attempting to follow an invalid proof in an earlier batch.
	_, err = f.main.Exec(`UPDATE memory_supports SET value='null';
 INSERT INTO memories VALUES('broken','scene:s','z','leaf','broken',
 '{"id":"broken","scope":{"kind":"scene","sceneId":"s","personId":"z"},"origin":"learned","status":"active","sources":[],"extra":NaN}');`)
	if err != nil {
		t.Fatal(err)
	}
	var malformed *jsjson.SyntaxError
	if err := run(); !errors.As(err, &malformed) {
		t.Fatalf("missing original JSON error: %v", err)
	}
}
