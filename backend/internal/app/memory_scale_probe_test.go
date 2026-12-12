package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

func TestMemoryScaleProbe(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv("HE_SCALE_ROWS"))
	if err != nil || n < 10 {
		t.Skip("set HE_SCALE_ROWS")
	}
	a, db := memoryDeleteApplication(t, "synthetic-token")
	appRequest(t, a, "PUT", "/api/scenes/scale", json.RawMessage(`{"id":"scale","adapterId":"fixture","accountId":"fixture","platformSceneId":"scale","kind":"group","name":"Scale","learningEnabled":true,"participationEnabled":false,"proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	settings := appRequest(t, a, "GET", "/api/settings", nil).(*jsjson.Object)
	for _, f := range []string{"memoryEpisodesEnabled", "memoryWorkingSetEnabled", "memoryGraphEnabled", "memorySemanticEnabled", "memoryExperienceEnabled"} {
		_ = settings.Set(f, true)
	}
	raw, e := jsjson.Marshal(settings)
	if e != nil {
		t.Fatal(e)
	}
	appRequest(t, a, "PUT", "/api/settings", json.RawMessage(raw))
	r := memoryPatchObject(t, json.RawMessage(`{"scope":{"kind":"scene","sceneId":"scale","personId":"person-0"},"content":"unique canonical sample","kind":"experience","importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`))
	if _, e = a.Semantic.Memory.Create(t.Context(), r); e != nil {
		t.Fatal(e)
	}
	seedMemoryScale(t, db, n, "scale")
	// A genuine lifecycle entry forces the Experience endpoint to do useful work,
	// while other pages have their own schema/qualification regressions.
	if _, e = db.Exec(`INSERT INTO memory_experience_policies VALUES('scale-due','scale',1,'{"id":"scale-due","version":1,"sceneId":"scale","action":"exact_person_before_semantic","condition":{"kind":"person_question","personId":"person-0"},"status":"active","supportIds":[],"counterexampleIds":[],"generationRoots":[],"generationFamilies":[],"createdAt":"2020-01-01T00:00:00.000Z","expiresAt":"2020-01-07T00:00:00.000Z"}')`); e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(a)
	defer srv.Close()
	paths := []string{"memory-episodes", "memory-working-set", "memory-people", "memory-people/profile", "memory-semantics", "memory-relations", "memory-experience"}
	type result struct {
		index, status int
		d             time.Duration
		err           error
		size          int
	}
	run := func(i int) result {
		path := paths[i]
		q := "?sceneId=scale"
		if path == "memory-experience" {
			q += "&status=suspended"
		}
		if strings.HasSuffix(path, "/profile") {
			q += "&personId=person-0"
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/"+path+q, nil)
		req.Header.Set("Authorization", "Bearer synthetic-token")
		start := time.Now()
		resp, err := srv.Client().Do(req)
		if err != nil {
			return result{i, 0, time.Since(start), err, 0}
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err == nil && !json.Valid(b) {
			err = fmt.Errorf("invalid JSON")
		}
		if err == nil && resp.StatusCode == 200 {
			check := map[string]string{"memory-episodes": "unique canonical sample", "memory-working-set": "unique canonical sample", "memory-people": "person-29", "memory-people/profile": "unique canonical sample", "memory-semantics": `"enabled":true`, "memory-relations": `"enabled":true`, "memory-experience": "scale-due"}
			if !strings.Contains(string(b), check[path]) {
				err = fmt.Errorf("missing expected fixture data: %s", path)
			}
		}
		return result{i, resp.StatusCode, time.Since(start), err, len(b)}
	}
	for _, phase := range []string{"serial", "concurrent", "active-writer", "held-writer"} {
		var writes atomic.Int32
		writerCtx, stopWriter := context.WithCancel(t.Context())
		writerDone := make(chan struct{})
		if phase == "active-writer" {
			go func() {
				defer close(writerDone)
				for i := 0; writerCtx.Err() == nil; i++ {
					body := fmt.Sprintf(`{"scope":{"kind":"scene","sceneId":"scale","personId":"writer"},"content":"concurrent fact %d","kind":"fact","importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`, i)
					v, e := jsjson.Parse(body)
					if e != nil {
						t.Error(e)
						return
					}
					if _, e = a.Semantic.Memory.Create(writerCtx, v.(*jsjson.Object)); e != nil {
						if writerCtx.Err() == nil {
							t.Errorf("application memory write: %v", e)
						}
						return
					}
					writes.Add(1)
					select {
					case <-time.After(50 * time.Millisecond):
					case <-writerCtx.Done():
						return
					}
				}
			}()
		} else {
			close(writerDone)
		}

		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if phase == "held-writer" {
			if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
		} else {
			conn.Close()
		}
		samples := make([][]result, len(paths))
		rounds := 5
		if n >= 100000 {
			rounds = 3
		}
		for k := 0; k < rounds; k++ {
			ch := make(chan result, len(paths))
			for i := range paths {
				if phase == "serial" {
					ch <- run(i)
				} else {
					go func() { ch <- run(i) }()
				}
			}
			for range paths {
				r := <-ch
				samples[r.index] = append(samples[r.index], r)
			}
			if phase == "held-writer" {
				break
			}
		}
		if phase == "held-writer" {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			conn.Close()
		}
		stopWriter()
		<-writerDone
		if phase == "active-writer" {
			t.Logf("concurrent authorized writes=%d", writes.Load())
			if writes.Load() == 0 {
				t.Error("did not overlap application writes")
			}
		}
		for i, rs := range samples {
			slices.SortFunc(rs, func(a, b result) int { return int(a.d - b.d) })
			failures := 0
			var witness result
			for _, r := range rs {
				if r.err != nil || r.status != 200 {
					failures++
					witness = r
				}
			}
			t.Logf("%s rows=%d %s median=%v max=%v failures=%d/%d response=%d", phase, n, paths[i], rs[len(rs)/2].d, rs[len(rs)-1].d, failures, len(rs), rs[0].size)
			if failures > 0 {
				t.Errorf("%s %s: status=%d, latency=%v, error=%v", phase, paths[i], witness.status, witness.d, witness.err)
			}
		}
	}
}

func seedMemoryScale(t *testing.T, db *sql.DB, n int, scene string) {
	t.Helper()
	_, e := db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n < ?),
 seed AS (SELECT printf('scale-%06d',n) id, CASE WHEN n<=? THEN ? ELSE 'scale-other' END scene, printf('person-%d',n%30) person, CASE WHEN n%3=0 THEN 'experience' ELSE 'fact' END kind FROM seq)
 INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
 SELECT id,'scene:'||scene,person,'fixture '||id,id,json_object('id',id,'scope',json_object('kind','scene','sceneId',scene,'personId',person),'origin','manual','locked',json('false'),'importance','medium','confidence',1,'status','active','kind',kind,'content','fixture '||id,'sources',json_array(),'learnedAt','2025-01-02T00:00:00.000Z') FROM seed`, n, n/2, scene)
	if e != nil {
		t.Fatal(e)
	}
}
