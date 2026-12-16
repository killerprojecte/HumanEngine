package memoryservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestPinnedDirectoryManyPresentations(t *testing.T) {
	s, f := serviceSetup(t)
	ctx := t.Context()
	people, rounds := 193, 1
	if v, e := strconv.Atoi(os.Getenv("HE_PEOPLE_NAMES_ROWS")); e == nil && v >= 193 {
		people = v
	}
	if v, e := strconv.Atoi(os.Getenv("HE_PEOPLE_NAMES_ROUNDS")); e == nil && v > 0 {
		rounds = v
	}
	_, err := f.main.Exec(`
		CREATE TABLE IF NOT EXISTS config(key TEXT PRIMARY KEY,value TEXT NOT NULL);
		UPDATE scenes SET value=json_set(value,'$.kind','group') WHERE id='s';
		WITH RECURSIVE ids(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n < ?)
		INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
		SELECT 'many-m-'||n,'scene:s',printf('many-p-%07d',n),'synthetic','many-fp-'||n,
		       json_object('id','many-m-'||n,'content','synthetic','scope',json_object('kind','scene','sceneId','s','personId',printf('many-p-%07d',n)),
		                   'kind','fact','origin','manual','status','active','locked',json('false'),'sources',json_array(),
		                   'importance','medium','confidence',1,'learnedAt','2026-11-02T00:00:00Z') FROM ids;
		WITH RECURSIVE ids(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n < ?)
		INSERT INTO config(key,value)
		SELECT 'identity:s:'||printf('many-p-%07d',n),json_object('senderDisplayName',char(9)||' Name '||n||char(8238)||' ')
		    FROM ids WHERE n%3<>0;
		INSERT INTO config VALUES('identity:foreign:many-p-0000003',json_object('senderDisplayName','never visible'));`, people, people)
	exposureMust(t, err)
	publisher, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	exposureMust(t, err)
	defer publisher.CloseAndWait(context.Background())
	read, err := s.BindAdminRead(publisher)
	exposureMust(t, err)
	samples := make([]time.Duration, 0, rounds)
	for i := 0; i < rounds; i++ {
		begin := time.Now()
		calls := 0
		_, err := read.PublishPeople(ctx, &PeopleQuery{SceneID: "s"}, func(status int, body []byte) error {
			calls++
			if status != http.StatusOK {
				return fmt.Errorf("status %d", status)
			}
			var got struct {
				SceneID string
				People  []struct {
					PersonID    string
					DisplayName *string
					RecordCount int
				}
			}
			if err := json.Unmarshal(body, &got); err != nil {
				return err
			}
			if got.SceneID != "s" || len(got.People) != people {
				return fmt.Errorf("scope=%s, people=%d", got.SceneID, len(got.People))
			}
			for j, row := range got.People {
				n := j + 1
				if row.PersonID != fmt.Sprintf("many-p-%07d", n) || row.RecordCount != 1 ||
					n%3 == 0 && row.DisplayName != nil ||
					n%3 != 0 && (row.DisplayName == nil || *row.DisplayName != fmt.Sprintf("Name %d", n)) {
					return fmt.Errorf("person %d malformed, reordered or wrong display name", n)
				}
			}
			return nil
		})
		exposureMust(t, err)
		if calls != 1 {
			t.Fatalf("published %d responses", calls)
		}
		samples = append(samples, time.Since(begin))
	}
	slices.Sort(samples)
	t.Logf("people=%d repetitions=%d median=%s max=%s", people, rounds, samples[len(samples)/2], samples[len(samples)-1])

	// Change a name between preparation and publication. The final gate must
	// use the current scene-local config and publish exactly one response.
	prepared := read.prepared
	changed, emitted := false, 0
	read.prepared = func(ctx context.Context, project func(*assertions.Reader) ([]byte, error), emit func([]byte) error) error {
		return prepared(ctx, func(r *assertions.Reader) ([]byte, error) {
			body, err := project(r)
			if err != nil || changed {
				return body, err
			}
			changed = true
			_, err = f.main.ExecContext(ctx, "UPDATE config SET value=json_object('senderDisplayName','Current name') WHERE key='identity:s:many-p-0000001'")
			return body, err
		}, emit)
	}
	_, err = read.PublishPeople(ctx, &PeopleQuery{SceneID: "s"}, func(status int, body []byte) error {
		emitted++
		var out struct {
			People []struct{ DisplayName string }
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return err
		}
		if status != http.StatusOK || len(out.People) != people || out.People[0].DisplayName != "Current name" {
			return fmt.Errorf("published obsolete presentation (status %d)", status)
		}
		return nil
	})
	read.prepared = prepared
	exposureMust(t, err)
	if !changed || emitted != 1 {
		t.Fatalf("name-only write=%t, publication count=%d", changed, emitted)
	}

	// A corrupt row late in the ordered output must never turn into a
	// missing nickname, even if earlier chunks had been successful.
	_, err = f.main.Exec("UPDATE config SET value='not-json' WHERE key='identity:s:many-p-0000193'")
	exposureMust(t, err)
	calls := 0
	_, err = read.PublishPeople(ctx, &PeopleQuery{SceneID: "s"}, func(int, []byte) error {
		calls++
		return nil
	})
	var syntax *jsjson.SyntaxError
	if !errors.As(err, &syntax) || calls != 0 {
		t.Fatalf("bad config must fail closed; err=%v publishes=%d", err, calls)
	}
}
