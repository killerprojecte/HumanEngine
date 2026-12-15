package sourceevents

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/ingressrouting"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/profileidentity"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestRuntimeIngressMetadataUsesOnlyInstalledReadOwner(t *testing.T) {
	f, runtime := runtimeFixture(t, Options{})
	f.main.SetMaxOpenConns(1)
	ctx := t.Context()
	scene := botruntime.Scene{SceneRef: dispatch.SceneRef{AdapterID: "adapter", AccountID: "42", Kind: "group", PlatformSceneID: "77"}}
	var e error
	scene.ID, e = profileidentity.OneBotID(scene.AdapterID, scene.AccountID, scene.Kind, scene.PlatformSceneID)
	if e != nil {
		t.Fatal(e)
	}
	stored := runtimeObject(t, `{"adapterId":"adapter","accountId":"42","kind":"group","platformSceneId":"77","name":"Ordinary","avatarUrl":"https://p.qlogo.cn/gh/77/77/100"}`)
	_ = stored.Set("id", scene.ID)
	runtimePut(t, f.main, "scenes", scene.ID, stringify(t, stored))
	runtimePut(t, f.main, "config", "identity:"+scene.ID+":sender", `{"senderDisplayName":"Preserved profile","senderPlatformId":"42","senderAvatarUrl":"https://q1.qlogo.cn/g?b=qq&nk=42&s=100"}`)
	runtimePut(t, f.main, "config", "settings", ingressSettings(t, true))
	message := runtimeObject(t, `{"id":"fresh","senderId":"sender","senderPlatformId":"42","origin":"live","status":"available","sentAt":"2026-11-01T00:00:00Z","receivedAt":"2026-11-01T00:00:00Z","parts":[{"type":"text","text":"hello"}]}`)
	_ = message.Set("sceneId", scene.ID)
	repo, e := ingressrouting.NewSQLiteRepository(f.main, f.authority)
	if e != nil {
		t.Fatal(e)
	}
	ordinaryScene, sceneOK, e := repo.Scene(ctx, scene.ID)
	if e != nil || !sceneOK {
		t.Fatalf("ordinary existing Scene: %v %v", sceneOK, e)
	}
	ordinaryIdentity, identityOK, e := repo.Identity(ctx, scene.ID, "sender")
	if e != nil || !identityOK {
		t.Fatalf("ordinary retained Identity: %v %v", identityOK, e)
	}
	reader, e := recovery.NewReadPublisher(ctx, f.main, f.authority)
	if e != nil {
		t.Fatal(e)
	}
	defer reader.CloseAndWait(context.Background())
	bound := runtime.WithReadPublisher(reader)
	publisherRepo := repo.WithReadPublisher(reader)
	conn, e := f.main.Conn(ctx)
	if e != nil {
		t.Fatal(e)
	}
	func() {
		defer conn.Close()
		// An ordinary pool checkout only, not a held SQLite transaction or
		// a publication/authority gap. These two existing metadata reads
		// must use the independently verified owner pool and exact same bytes.
		legacyCtx, stop := context.WithTimeout(ctx, 20*time.Millisecond)
		_, _, unchanged := repo.Scene(legacyCtx, scene.ID)
		stop()
		if !errors.Is(unchanged, context.DeadlineExceeded) {
			t.Fatalf("unbound repository did not retain its ordinary path: %v", unchanged)
		}
		readCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		if e := bound.RouteIngress(readCtx, scene, message); e != nil {
			t.Fatal(e)
		}
		matching, ok, e := publisherRepo.Scene(readCtx, scene.ID)
		if e != nil || !ok || stringify(t, ordinaryScene) != stringify(t, matching) {
			t.Fatalf("published Scene changed: %v %v", ok, e)
		}
		matching, ok, e = publisherRepo.Identity(readCtx, scene.ID, "sender")
		if e != nil || !ok || stringify(t, ordinaryIdentity) != stringify(t, matching) {
			t.Fatalf("published Identity changed: %v %v", ok, e)
		}
	}()
	other, _ := runtimeFixture(t, Options{})
	foreign, e := recovery.NewReadPublisher(ctx, other.main, other.authority)
	if e != nil {
		t.Fatal(e)
	}
	defer foreign.CloseAndWait(context.Background())
	if e := runtime.WithReadPublisher(foreign).RouteIngress(ctx, scene, message); e == nil || e.Error() != "recovery_read_owner_mismatch" {
		t.Fatalf("foreign publisher unexpectedly accepted: %v", e)
	}
	t.Run("discovery-and-identity-still-persist", func(t *testing.T) {
		newScene := scene
		newScene.PlatformSceneID = "88"
		newScene.ID, e = profileidentity.OneBotID(newScene.AdapterID, newScene.AccountID, newScene.Kind, newScene.PlatformSceneID)
		if e != nil {
			t.Fatal(e)
		}
		newMessage := message.Clone()
		_ = newMessage.Set("sceneId", newScene.ID)
		_ = newMessage.Set("senderDisplayName", "A new person")
		if _, exists, e := publisherRepo.Scene(ctx, newScene.ID); e != nil || exists {
			t.Fatalf("unexpected existing scene: %v %v", exists, e)
		}
		if e := bound.RouteIngress(ctx, newScene, newMessage); e != nil {
			t.Fatalf("normal discovery/identity write: %v", e)
		}
		persisted, exists, e := repo.Scene(ctx, newScene.ID)
		stored, ok := persisted.(*jsjson.Object)
		if e != nil || !exists || !ok || str(stored, "id") != newScene.ID ||
			str(stored, "avatarUrl") != "https://p.qlogo.cn/gh/88/88/100" || get(stored, "participationEnabled") != false {
			t.Fatalf("ordinary guarded discovery differs: %v %v %v", persisted, exists, e)
		}
		identity, exists, e := repo.Identity(ctx, newScene.ID, "sender")
		if e != nil || !exists || stringify(t, identity) != `{"senderDisplayName":"A new person","senderPlatformId":"42","senderAvatarUrl":"https://q1.qlogo.cn/g?b=qq&nk=42&s=100"}` {
			t.Fatalf("ordinary guarded identity differs: %v %v %v", identity, exists, e)
		}
	})
	// Ordinary source enrollment still uses the original guarded writer.
	status, trusted, e := bound.Observe(ctx, scene, message, nil)
	if e != nil || status != "new" || trusted == nil || get(trusted, "sourceEventRef") == nil {
		t.Fatalf("ordinary final ingress: %q %v %v", status, trusted, e)
	}
}
