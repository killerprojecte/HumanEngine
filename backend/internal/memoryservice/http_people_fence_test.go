package memoryservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/mattn/go-sqlite3"
)

// Use real immutable roots and learned leaves. A separate non-waiting handle
// distinguishes projection time from time spent holding the sidecar fence.
func peopleFenceFixture(t *testing.T, leaves int, firstParentExtra string) (*AdminRead, scopedFixture, *sql.DB) {
	t.Helper()
	ctx := t.Context()
	s, f := serviceSetup(t)
	gate, err := recovery.ReadGate(ctx, f.main)
	exposureMust(t, err)
	var path string
	exposureMust(t, f.main.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	_, err = recovery.AuthorityPath(path, gate.Authority)
	exposureMust(t, err)
	other, err := sql.Open("sqlite3", filepath.Join(gate.Authority, "authority.sqlite")+"?mode=rw&_busy_timeout=0")
	exposureMust(t, err)
	other.SetMaxOpenConns(1)
	t.Cleanup(func() { exposureMust(t, other.Close()) })
	_, err = f.main.Exec(`CREATE TABLE IF NOT EXISTS config(key TEXT PRIMARY KEY,value TEXT NOT NULL);
		UPDATE scenes SET value=json_set(value,'$.kind','group') WHERE id='s'`)
	exposureMust(t, err)
	ids := [2]string{}
	for i := range ids {
		root, e := s.Create(ctx, parseObject(t, fmt.Sprintf(`{"scope":{"kind":"scene","sceneId":"s"},"kind":"fact","content":"Synthetic root %d","sources":[]%s}`, i, firstParentExtra)))
		exposureMust(t, e)
		ids[i] = text(root, "id")
		firstParentExtra = ""
	}
	_, err = f.main.Exec(`WITH RECURSIVE leaves(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM leaves WHERE n<?)
		INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
		SELECT 'leaf-'||n,'scene:s','p','Synthetic','leaf-'||n,
		json_object('id','leaf-'||n,'scope',json_object('kind','scene','sceneId','s','personId','p'),
		'kind','fact','content','Synthetic','origin','learned','lineageStatus','verified',
		'status','active','sources',json_array(),'importance','medium','confidence',1,
		'locked',json('false'),'learnedAt','2026-10-28T12:00:00.000Z') FROM leaves`, leaves)
	exposureMust(t, err)
	_, err = f.main.Exec(`WITH roots AS (SELECT json_group_array(assertion_id) ids,
		json_group_array(json_object('id',assertion_id,'version',version,'deletionEpoch',deletion_epoch)) refs
		FROM memory_assertion_state WHERE assertion_id IN (?,?) AND deleted=0)
		INSERT INTO memory_supports(memory_id,value) SELECT id,json_array(json_object(
		'sources',json_array(json_object('sceneId','s','messageId',id,'senderId','p')),
		'parents',json(roots.ids),'parentReferences',json(roots.refs)))
		FROM memories CROSS JOIN roots WHERE person_id='p' AND json_array_length(roots.ids)=2`, ids[0], ids[1])
	exposureMust(t, err)
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	exposureMust(t, err)
	t.Cleanup(func() { exposureMust(t, publisher.CloseAndWait(context.Background())) })
	admin, err := s.BindAdminRead(publisher)
	exposureMust(t, err)
	return admin, f, other
}

func peopleFenceHeld(t *testing.T, other *sql.DB) bool {
	t.Helper()
	_, err := other.Exec("BEGIN IMMEDIATE; ROLLBACK")
	if err == nil {
		return false
	}
	var native sqlite3.Error
	if !errors.As(err, &native) || native.Code != sqlite3.ErrBusy {
		t.Fatal(err)
	}
	return true
}

func peopleFenceCount(t *testing.T, b []byte) int {
	t.Helper()
	var body struct {
		People []struct {
			PersonID    string
			RecordCount int
		}
	}
	exposureMust(t, json.Unmarshal(b, &body))
	if len(body.People) == 0 {
		return 0
	}
	if len(body.People) != 1 || body.People[0].PersonID != "p" {
		t.Fatal(string(b))
	}
	return body.People[0].RecordCount
}

// Inject exactly one transition after all eligibility checks but before the
// prepared WAL view is retired. No delays or goroutine scheduling are needed.
func observePeopleFence(t *testing.T, admin *AdminRead, other *sql.DB, afterFirst func(), wantFirst int) (passes, offers, count int, err error) {
	t.Helper()
	publish := admin.prepared
	defer func() { admin.prepared = publish }()
	admin.prepared = func(ctx context.Context, read func(*assertions.Reader) ([]byte, error), emit func([]byte) error) error {
		return publish(ctx, func(reader *assertions.Reader) ([]byte, error) {
			passes++
			held := peopleFenceHeld(t, other)
			start := time.Now()
			body, e := read(reader)
			elapsed := time.Since(start)
			if e != nil {
				return nil, e
			}
			got := peopleFenceCount(t, body)
			t.Logf("qualification=%d count=%d sidecarHeld=%t elapsed=%s", passes, got, held, elapsed)
			if held != peopleFenceHeld(t, other) {
				t.Fatal("inconsistent sidecar ownership")
			}
			if passes == 1 {
				if held || got != wantFirst {
					t.Fatalf("first view: held=%v count=%d", held, got)
				}
				afterFirst()
			}
			return body, nil
		}, emit)
	}
	_, err = admin.PublishPeople(t.Context(), &PeopleQuery{SceneID: "s"}, func(status int, b []byte) error {
		offers++
		if status != http.StatusOK || !peopleFenceHeld(t, other) {
			t.Fatalf("unfenced output or unexpected HTTP status: %d", status)
		}
		count = peopleFenceCount(t, b)
		return nil
	})
	if peopleFenceHeld(t, other) {
		t.Fatal("sidecar reservation leaked")
	}
	return
}

func TestPeopleDirectoryPreparedInterleaving(t *testing.T) {
	const leaves = 3
	for _, change := range []string{"unchanged", "main-only", "other-scene", "recall", "rolled-back", "ack-rolled-back", "aba"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			a, f, other := peopleFenceFixture(t, leaves, "")
			passes, offers, count, err := observePeopleFence(t, a, other, func() {
				var e error
				switch change {
				case "main-only":
					_, e = f.main.Exec("INSERT INTO config VALUES('identity:other:p','{}')")
				case "other-scene", "recall", "ack-rolled-back":
					e = f.store.Transaction(ctx, func(s *assertions.Store) error {
						if change == "other-scene" {
							return s.RecallSource("other", "leaf-1")
						}
						if e := s.RecallSource("s", "leaf-1"); e != nil {
							return e
						}
						if change == "ack-rolled-back" {
							return sql.ErrTxDone
						}
						return nil
					})
					if change == "ack-rolled-back" && errors.Is(e, sql.ErrTxDone) {
						e = nil
					}
				case "rolled-back":
					_, e = f.main.Exec("BEGIN IMMEDIATE; INSERT INTO recall_tombstones VALUES('s','leaf-1','rollback'); ROLLBACK")
				case "aba":
					_, e = other.Exec("UPDATE identity SET format=2; UPDATE identity SET format=1")
				}
				exposureMust(t, e)
			}, leaves)
			if change == "ack-rolled-back" || change == "aba" {
				if err == nil || !strings.Contains(err.Error(), "recovery_authority_head_changed") || offers != 0 || passes != 1 {
					t.Fatal(passes, offers, err)
				}
				return
			}
			exposureMust(t, err)
			want := leaves
			if change == "recall" {
				want--
			}
			if offers != 1 || count != want || passes > 2 || (change == "unchanged" || change == "rolled-back") && passes != 1 {
				t.Fatal(passes, offers, count)
			}
		})
	}
}
