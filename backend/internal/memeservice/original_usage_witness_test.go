package memeservice

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func TestOriginalReadWitnessSeparatesUsageFromQualification(t *testing.T) {
	ctx := t.Context()
	f, s := newTestService(t)
	saveMemeScene(t, f, fields("id", "s", "adapterId", "a", "accountId", "b", "learningEnabled", true))
	c := Context{SceneID: "s"}
	hash := digest([]byte("fixture"))
	id := identity("s", hash)
	asset := fields("id", id, "contentHash", hash, "bytes", float64(7), "format", "png",
		"disabled", false, "available", true, "usageCount", float64(0), "tags", emptyTags(),
		"sources", []any{fields("sceneId", "s", "messageId", "m", "senderId", "p")})
	if err := s.transaction(ctx, func(p *scope) error { return p.write(asset) }); err != nil {
		t.Fatal(err)
	}

	capture := func() *recovery.ReadWitness {
		t.Helper()
		var w *recovery.ReadWitness
		if err := f.authority.WithWriteSession(ctx, f.main, func(ws *recovery.WriteSession) error {
			var err error
			w, err = ws.CaptureReadWitness(func() error {
				o, e := s.OriginalWithSession(ctx, ws, c, id)
				if e != nil {
					return e
				}
				if o.ContentType != "image/png" || o.Hash != hash || o.Bytes != 7 || !strings.HasSuffix(o.Path, id+".png") {
					return errors.New("wrong qualified original")
				}
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return w
	}
	verify := func(name string, w *recovery.ReadWitness, want error) {
		t.Helper()
		accepted := false
		err := f.authority.Publish(ctx, f.main, func(conn *sql.Conn) ([]byte, error) { return nil, w.Verify(ctx, conn) }, func([]byte) error { accepted = true; return nil })
		if !errors.Is(err, want) || accepted != (want == nil) {
			t.Fatalf("%s: accepted=%v err=%v want=%v", name, accepted, err, want)
		}
	}

	// The physical receipt may be counted after the browser has qualified the
	// file but before it has finished decoding it. Neither SQL nor emit is retried.
	w := capture()
	verify("no change", w, nil)
	for n := 1; n <= 2; n++ {
		if err := s.RecordUsage(ctx, c, id); err != nil {
			t.Fatal(err)
		}
		detail, err := s.AdminGet(ctx, id)
		if err != nil || num(get(detail, "usageCount")) != float64(n) || str(get(detail, "lastUsedAt")) == "" {
			t.Fatalf("detail statistics at %d: %v", n, err)
		}
		page, err := s.AdminPage(ctx, PageOptions{})
		if err != nil || len(page.Items) != 1 || num(get(page.Items[0], "usageCount")) != float64(n) || get(page.Items[0], "lastUsedAt") != get(detail, "lastUsedAt") {
			t.Fatalf("page statistics at %d: %v", n, err)
		}
		verify("physical usage", w, nil)
	}

	// Change one field of the raw row without advancing the independent gate.
	// Even unknown fields and nested keys with the same name must still bind.
	current, err := s.AdminGet(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	replace := func(value *Object) {
		t.Helper()
		if _, err := f.main.ExecContext(ctx, "UPDATE main.meme_assets SET value=? WHERE id=?", stringify(value), id); err != nil {
			t.Fatal(err)
		}
	}
	changes := fields("id", strings.Repeat("a", 64), "disabled", true, "available", false,
		"knownOnly", true, "shared", true, "privacyReviewed", true, "format", "jpeg",
		"contentHash", strings.Repeat("b", 64), "bytes", float64(8), "sources", []any{},
		"futureField", fields("usageCount", float64(3)))
	for _, change := range changes.Members() {
		w := capture()
		altered := current.Clone()
		set(altered, change.Key, change.Value)
		replace(altered)
		verify(change.Key, w, recovery.ErrReadWitnessChanged)
		replace(current)
	}

	w = capture()
	if _, err := f.main.ExecContext(ctx, "INSERT INTO main.recall_tombstones VALUES('s','m','2026-12-12T01:02:03Z')"); err != nil {
		t.Fatal(err)
	}
	verify("recall", w, recovery.ErrReadWitnessChanged)
}
