package app

import (
	"cmp"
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
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceevents"
)

func TestMemoryScaleProbe(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv("HE_SCALE_ROWS"))
	if err != nil || n < 10 {
		t.Skip("set HE_SCALE_ROWS")
	}
	a, db := memoryDeleteApplication(t, "synthetic-token")
	appRequest(t, a, "PUT", "/api/scenes/scale", json.RawMessage(`{"id":"scale","adapterId":"fixture","accountId":"fixture","platformSceneId":"scale","kind":"group","name":"Scale","learningEnabled":true,"participationEnabled":false,"proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	// Keep one fixed read oracle while generating genuine concurrent
	// authority writes from a different scene. Mixed same-scene learning
	// has its own installed ingress fixture.
	appRequest(t, a, "PUT", "/api/scenes/scale-write", json.RawMessage(`{"id":"scale-write","adapterId":"fixture","accountId":"fixture","platformSceneId":"scale-write","kind":"group","name":"Concurrent writes","learningEnabled":false,"participationEnabled":false,"proactiveEnabled":false,"memoryReadEnabled":true,"personalizationEnabled":true}`))
	settings := appRequest(t, a, "GET", "/api/settings", nil).(*jsjson.Object)
	for _, f := range []string{"memoryEpisodesEnabled", "memoryWorkingSetEnabled", "memoryGraphEnabled", "memorySemanticEnabled", "memoryExperienceEnabled"} {
		_ = settings.Set(f, true)
	}
	raw, e := jsjson.Marshal(settings)
	if e != nil {
		t.Fatal(e)
	}
	appRequest(t, a, "PUT", "/api/settings", json.RawMessage(raw))
	hot := seedMemoryScale(t, db, n, "scale")
	proofRows, _ := strconv.Atoi(os.Getenv("HE_SCALE_PROOF_ROWS"))
	if proofRows != 0 {
		seedMemoryScaleProofs(t, a, db, "scale", hot, proofRows)
	}
	r := memoryPatchObject(t, json.RawMessage(`{"scope":{"kind":"scene","sceneId":"scale","personId":"person-0"},"content":"unique canonical sample","kind":"experience","importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`))
	if _, e = a.Semantic.Memory.Create(t.Context(), r); e != nil {
		t.Fatal(e)
	}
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
			if os.Getenv("HE_SCALE_PAGED_PROFILE") == "1" {
				q += "&page=1&limit=20"
			}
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
			} else if path == "memory-people" {
				err = verifyScalePeople(b, hot)
			} else if proofRows >= 60 && strings.HasSuffix(path, "/profile") && !strings.Contains(string(b), `"origin":"learned"`) {
				err = fmt.Errorf("verified leaves absent from current profile")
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
					body := fmt.Sprintf(`{"scope":{"kind":"scene","sceneId":"scale-write","personId":"writer"},"content":"concurrent fact %d","kind":"fact","importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`, i)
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
		if override, err := strconv.Atoi(os.Getenv("HE_SCALE_ROUNDS")); err == nil && override > 0 {
			rounds = override
		}
		requests := len(paths)
		if phase != "serial" && os.Getenv("HE_SCALE_EIGHT_READERS") == "1" {
			requests++
		}
		for k := 0; k < rounds; k++ {
			ch := make(chan result, requests)
			for j := range requests {
				i := j % len(paths)
				if phase == "serial" {
					ch <- run(i)
				} else {
					go func() { ch <- run(i) }()
				}
			}
			for range requests {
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
			slices.SortFunc(rs, func(a, b result) int { return cmp.Compare(a.d, b.d) })
			failures := 0
			var witness result
			for _, r := range rs {
				if r.err != nil || r.status != 200 {
					failures++
					witness = r
				}
			}
			t.Logf("%s rows=%d %s median=%v max=%v failures=%d/%d response=%d", phase, n, paths[i], rs[len(rs)/2].d, rs[len(rs)-1].d, failures, len(rs), rs[0].size)
			if len(rs) >= 20 {
				t.Logf("%s rows=%d %s p95=%v p99=%v (n=%d)", phase, n, paths[i], rs[(95*len(rs)+99)/100-1].d, rs[(99*len(rs)+99)/100-1].d, len(rs))
			}
			if failures > 0 {
				t.Errorf("%s %s: status=%d, latency=%v, error=%v", phase, paths[i], witness.status, witness.d, witness.err)
			}
		}
	}
}

func seedMemoryScale(t *testing.T, db *sql.DB, n int, scene string) int {
	t.Helper()
	hot := n / 2
	if override, err := strconv.Atoi(os.Getenv("HE_SCALE_HOT_ROWS")); err == nil && override > 0 && override <= n {
		hot = override
	}
	_, e := db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n < ?),
 seed AS (SELECT printf('00000000-0000-4000-8000-%012d',n) id, CASE WHEN n<=? THEN ? ELSE 'scale-other' END scene, printf('person-%d',n%30) person, CASE WHEN n%3=0 THEN 'experience' ELSE 'fact' END kind FROM seq)
 INSERT INTO memories(id,scope_key,person_id,content,fingerprint,value)
 SELECT id,'scene:'||scene,person,'fixture '||id,id,json_object('id',id,'scope',json_object('kind','scene','sceneId',scene,'personId',person),'origin','manual','locked',json('false'),'importance','medium','confidence',1,'status','active','kind',kind,'content','fixture '||id,'sources',json_array(),'learnedAt','2025-01-02T00:00:00.000Z') FROM seed`, n, hot, scene)
	if e != nil {
		t.Fatal(e)
	}
	checkpointMemoryScale(t, db)
	return hot
}

func checkpointMemoryScale(t *testing.T, db *sql.DB) {
	t.Helper()
	// Seeding is setup, not measured writer load. Drain the seed WAL so a
	// long write transaction does not double the fixture disk footprint.
	var busy, logFrames, applied int
	if e := db.QueryRowContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &applied); e != nil || busy != 0 {
		t.Fatalf("seed checkpoint failed: busy=%d log=%d applied=%d, %v", busy, logFrames, applied, e)
	}

}

func seedMemoryScaleProofs(t *testing.T, a *Application, db *sql.DB, scene string, hot, proofRows int) {
	t.Helper()
	if proofRows < 0 || proofRows > hot {
		t.Fatalf("proof rows %d outside hot group of %d", proofRows, hot)
	}
	// Real writer-created immutable parent versions, with group-wide scope.
	// Leaf evidence is deterministic; no provider calls are involved.
	parentCount := 2
	if value := os.Getenv("HE_SCALE_PROOF_PARENT_COUNT"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 2 || parsed > 1024 {
			t.Fatalf("HE_SCALE_PROOF_PARENT_COUNT must be between 2 and 1024: %q", value)
		}
		parentCount = parsed
	}
	parentIDs := make([]string, parentCount)
	for i := range parentIDs {
		raw := fmt.Sprintf(`{"scope":{"kind":"scene","sceneId":%q},"content":"verification root %d","kind":"fact","importance":"medium","confidence":1,"status":"active","locked":false,"sources":[]}`, scene, i)
		record, err := a.Semantic.Memory.Create(t.Context(), memoryPatchObject(t, json.RawMessage(raw)))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := record.Get("id")
		parentIDs[i], _ = id.(string)
		if parentIDs[i] == "" {
			t.Fatal("missing real parent id")
		}
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	lo := fmt.Sprintf("00000000-0000-4000-8000-%012d", hot-proofRows+1)
	hi := fmt.Sprintf("00000000-0000-4000-8000-%012d", hot)
	count, err := tx.Exec(`UPDATE memories SET value=json_set(value,'$.origin','learned','$.lineageStatus','verified')
	WHERE scope_key='scene:'||? AND id BETWEEN ? AND ?`, scene, lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := count.RowsAffected(); n != int64(proofRows) {
		t.Fatalf("marked %d leaves, wanted %d", n, proofRows)
	}
	rawParents, err := json.Marshal(parentIDs)
	if err != nil {
		t.Fatal(err)
	}
	// Every child still has two real bound revisions. Cycling adjacent
	// roots stresses cache density without increasing per-child proof depth.
	count, err = tx.Exec(`WITH roots AS (
	  SELECT CAST(p.key AS INTEGER) AS ordinal,s.assertion_id,s.version,s.deletion_epoch
	  FROM json_each(?) AS p JOIN memory_assertion_state AS s ON s.assertion_id=p.value AND s.deleted=0
	)
	INSERT INTO memory_supports(memory_id,value)
	SELECT m.id,json_array(json_object(
	  'id','scenario-proof','sources',json_array(json_object('sceneId',?,'messageId',
	  'legacy-source-'||substr(m.id,25),'senderId',m.person_id)),
	  'parents',json_array(a.assertion_id,b.assertion_id),
	  'parentReferences',json_array(
	    json_object('id',a.assertion_id,'version',a.version,'deletionEpoch',a.deletion_epoch),
	    json_object('id',b.assertion_id,'version',b.version,'deletionEpoch',b.deletion_epoch)
	  )
	)) FROM memories AS m
	JOIN roots AS a ON a.ordinal=CAST(substr(m.id,25) AS INTEGER)%?
	JOIN roots AS b ON b.ordinal=(a.ordinal+1)%?
	WHERE m.scope_key='scene:'||? AND m.id BETWEEN ? AND ?`,
		string(rawParents), scene, parentCount, parentCount, scene, lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := count.RowsAffected(); n != int64(proofRows) {
		t.Fatalf("seeded %d leaves, wanted %d", n, proofRows)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("HE_SCALE_REGISTERED_SOURCES") == "1" {
		registerScaleProofSources(t, a, db, scene, hot, proofRows)
	}
	checkpointMemoryScale(t, db)
	t.Logf("proof fixture: %d verified leaves, two version-bound parents per leaf, %d distinct roots", proofRows, parentCount)
}

func registerScaleProofSources(t *testing.T, a *Application, db *sql.DB, scene string, hot, proofRows int) {
	t.Helper()
	ctx := t.Context()
	refs := make([]string, 0, proofRows)
	for n := hot - proofRows + 1; n <= hot; n++ {
		source := sourceevents.Identity{
			SceneID: scene, AdapterID: "fixture", AccountID: "fixture",
			MessageID: fmt.Sprintf("legacy-source-%012d", n), SenderID: fmt.Sprintf("person-%d", n%30),
		}
		result, err := a.Engine.Sources.Observe(ctx, sourceevents.Change{
			Kind: "ingress", Identity: source, BodyHash: fmt.Sprintf("%064x", n),
		})
		if err != nil || result.Ref == nil {
			t.Fatalf("register proof source %d: %v (%+v)", n, err, result)
		}
		ref, err := jsjson.Stringify(result.Ref.Value())
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
		// Keep synthetic setup bounded even on 50,000 source registrations;
		// no measured read has started yet.
		if len(refs)%1000 == 0 {
			checkpointMemoryScale(t, db)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `UPDATE memory_supports SET value=json_set(value,'$[0].sources[0].eventRef',json(?))
		WHERE memory_id=? AND json_extract(value,'$[0].sources[0].messageId')=?`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	for i, ref := range refs {
		n := hot - proofRows + i + 1
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
		res, err := stmt.ExecContext(ctx, ref, id, fmt.Sprintf("legacy-source-%012d", n))
		if err != nil {
			t.Fatal(err)
		}
		if updated, err := res.RowsAffected(); err != nil || updated != 1 {
			t.Fatalf("bind registered source %d: changed=%d, %v", n, updated, err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Logf("registered source fixture: %d independent ingress heads and exact eventRefs", len(refs))
}

func verifyScalePeople(body []byte, hot int) error {
	var directory struct {
		SceneID string `json:"sceneId"`
		People  []struct {
			PersonID    string `json:"personId"`
			RecordCount int    `json:"recordCount"`
		} `json:"people"`
	}
	if err := json.Unmarshal(body, &directory); err != nil {
		return err
	}
	if directory.SceneID != "scale" {
		return fmt.Errorf("person result escaped requested scene: %q", directory.SceneID)
	}
	expected := make(map[string]int, 30)
	for person := 0; person < 30; person++ {
		// Raw fixture IDs run 1..hot, with a separate writer-created
		// experience for person-0. The two proof roots have no person.
		first := person
		if first == 0 {
			first = 30
		}
		if hot >= first {
			expected[fmt.Sprintf("person-%d", person)] = 1 + (hot-first)/30
		}
	}
	expected["person-0"]++
	for _, person := range directory.People {
		want, ok := expected[person.PersonID]
		if !ok || person.RecordCount != want {
			return fmt.Errorf("person %q: observed %d, expected %d (present=%t)", person.PersonID, person.RecordCount, want, ok)
		}
		delete(expected, person.PersonID)
	}
	if len(expected) != 0 {
		return fmt.Errorf("person directory missing %d expected entries", len(expected))
	}
	return nil
}
