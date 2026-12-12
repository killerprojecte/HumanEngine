package memoryservice

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// Both GETs read initial flags and current plans before their final prepared
// publication. Interleave a local intent at each of those earlier boundaries.
func TestWorkspaceAdminReadsDuringLocalIntent(t *testing.T) {
	schemas, err := contract.NewSchemas()
	exposureMust(t, err)
	for _, stage := range []string{"episodes", "working-set", "plans"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			s, f := serviceSetup(t)
			_, err := f.main.Exec(`CREATE TABLE IF NOT EXISTS config(key TEXT PRIMARY KEY,value TEXT NOT NULL);
				UPDATE scenes SET value=json_set(value,'$.kind','group') WHERE id='s';
				INSERT INTO config VALUES('settings',json_set(?,'$.memoryEpisodesEnabled',json('true'),'$.memoryWorkingSetEnabled',json('true')))`, string(contract.DefaultSettingsInput()))
			exposureMust(t, err)
			p, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
			exposureMust(t, err)
			t.Cleanup(func() { exposureMust(t, p.CloseAndWait(context.Background())) })
			d := s.d
			d.ReadPublisher = p
			s, err = New(d)
			exposureMust(t, err)
			episodes, err := s.BindEpisodesAdminRead(p, schemas)
			exposureMust(t, err)
			workspace, err := s.BindWorkingSetAdminRead(p, schemas)
			exposureMust(t, err)
			inGap := make(chan struct{})
			finished := make(chan error, 1)
			startWrite := func() {
				go func() {
					finished <- f.recovery.WithWriteSession(ctx, f.main, func(tx *recovery.WriteSession) error {
						if _, e := tx.AppendIntent(recovery.Source{SceneID: "other", MessageID: "other-message"}); e != nil {
							return e
						}
						if _, e := tx.Exec("INSERT INTO recall_tombstones VALUES('other','other-message','recalled')"); e != nil {
							return e
						}
						close(inGap)
						select {
						case <-time.After(50 * time.Millisecond):
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					})
				}()
				select {
				case <-inGap:
				case e := <-finished:
					t.Fatal("writer failed before intent", e)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if stage == "plans" {
				read := s.readCurrentPlans
				s.readCurrentPlans = func(ctx context.Context, fn func(*commitments.ReadService) error) error {
					startWrite()
					return read(ctx, fn)
				}
			} else {
				startWrite()
			}
			var status, offers int
			emit := func(code int, _ []byte) error { status = code; offers++; return nil }
			query := EpisodesQuery{SceneID: "s"}
			began := time.Now()
			if stage == "working-set" {
				_, err = workspace(ctx, &WorkingSetQuery{EpisodesQuery: query}, emit)
			} else {
				_, err = episodes(ctx, &query, emit)
			}
			t.Logf("status=%d offers=%d elapsed=%s err=%v", status, offers, time.Since(began), err)
			select {
			case e := <-finished:
				exposureMust(t, e)
			case <-ctx.Done():
				t.Fatal("writer or plans stage did not complete", ctx.Err())
			}
			if err != nil || status != http.StatusOK || offers != 1 {
				t.Fatalf("status=%d offers=%d err=%v", status, offers, err)
			}
		})
	}
}
