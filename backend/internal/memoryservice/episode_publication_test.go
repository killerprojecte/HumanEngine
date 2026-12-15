package memoryservice

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// Exercise the same gap as the old workspace-write trigger without a production
// hook: recall after candidate qualification, before the final publication.
func TestEpisodeAdminRequalifiesAfterPreparedPage(t *testing.T) {
	ctx := t.Context()
	base, f := serviceSetup(t)
	_, err := f.main.Exec(`UPDATE scenes SET value=json_set(value, '$.kind','group') WHERE id='s';
        CREATE TABLE config(key TEXT PRIMARY KEY,value TEXT NOT NULL);
        INSERT INTO config VALUES('settings',json_set(?, '$.memoryEpisodesEnabled',json('true')))`, string(contract.DefaultSettingsInput()))
	exposureMust(t, err)
	p, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
	exposureMust(t, err)
	t.Cleanup(func() { exposureMust(t, p.CloseAndWait(context.Background())) })
	d := base.d
	d.ReadPublisher = p
	s, err := New(d)
	exposureMust(t, err)
	schemas, err := contract.SharedSchemas()
	exposureMust(t, err)
	query, err := s.BindEpisodesAdminRead(p, schemas)
	exposureMust(t, err)
	_, err = s.Create(ctx, parseObject(t, `{"scope":{"kind":"scene","sceneId":"s"},"kind":"experience","content":"OLD_OBSERVATION","sources":[{"sceneId":"s","messageId":"witness","senderId":"speaker"}]}`))
	exposureMust(t, err)
	var body string
	var status int
	capture := func() (bool, error) {
		body, status = "", 0
		return query(ctx, &EpisodesQuery{SceneID: "s"}, func(code int, raw []byte) error { status, body = code, string(raw); return nil })
	}
	started, err := capture()
	if !started || err != nil || status != http.StatusOK || !strings.Contains(body, "OLD_OBSERVATION") {
		t.Fatalf("before recall: %v %v %d %s", started, err, status, body)
	}
	plans := s.readCurrentPlans
	s.readCurrentPlans = func(ctx context.Context, fn func(*commitments.ReadService) error) error {
		if err := plans(ctx, fn); err != nil {
			return err
		}
		_, err := s.Recall(ctx, "s", "witness")
		return err
	}
	started, err = capture()
	if !started || err == nil || err.Error() != "memory_episodes_changed" || status != 0 || body != "" {
		t.Fatalf("recalled body crossed publication: %v %v %d %s", started, err, status, body)
	}
	s.readCurrentPlans = plans
	started, err = capture()
	if !started || err != nil || status != http.StatusOK || strings.Contains(body, "OLD_OBSERVATION") {
		t.Fatalf("after recall: %v %v %d %s", started, err, status, body)
	}
}
