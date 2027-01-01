package ingressrouting

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/scenestore"
)

// SQLiteRepository borrows the shared coordinator and main pool. Its owner must
// outlive the router; it does not open another authority or enroll a database.
type SQLiteRepository struct {
	main      *sql.DB
	authority *recovery.Authority
	scenes    *scenestore.Store
	reader    *recovery.ReadPublisher
}

func NewSQLiteRepository(main *sql.DB, authority *recovery.Authority) (*SQLiteRepository, error) {
	if main == nil || authority == nil {
		return nil, errors.New("ingress_repository_required")
	}
	return &SQLiteRepository{main: main, authority: authority, scenes: &scenestore.Store{Main: main, Authority: authority}}, nil
}

// WithReadPublisher binds metadata reads to the installed owner's read-only
// pool. PublishSnapshot verifies that exact owner and every current publication.
// Discovery/identity writes still use the original writer.
func (r *SQLiteRepository) WithReadPublisher(reader *recovery.ReadPublisher) *SQLiteRepository {
	bound := *r
	bound.reader = reader
	return &bound
}

// WithReadPublisher only changes native ingress metadata reads. A router with
// another backing store retains its original behavior.
func (r *Router) WithReadPublisher(reader *recovery.ReadPublisher) *Router {
	if r == nil {
		return nil
	}
	if owner, ok := r.repository.(*SQLiteRepository); ok {
		return &Router{repository: owner.WithReadPublisher(reader)}
	}
	return r
}

func (r *SQLiteRepository) value(ctx context.Context, query, key string) (value any, exists bool, err error) {
	key, err = jsjson.UTF8Text(key)
	if err != nil {
		return nil, false, err
	}
	err = r.authority.PublishSnapshot(ctx, r.main, r.reader, func(conn *sql.Conn) ([]byte, error) {
		var raw string
		e := conn.QueryRowContext(ctx, query, key).Scan(&raw)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, nil
		}
		if e != nil {
			return nil, e
		}
		exists = true
		value, e = jsjson.Parse(raw)
		return nil, e
	}, func([]byte) error { return nil })
	if err != nil {
		return nil, false, err
	}
	return
}
func (r *SQLiteRepository) Scene(ctx context.Context, id string) (any, bool, error) {
	return r.value(ctx, "SELECT value FROM scenes WHERE id=?", id)
}
func (r *SQLiteRepository) SaveScene(ctx context.Context, scene *jsjson.Object) error {
	_, err := r.scenes.Save(ctx, scene)
	return err
}
func (r *SQLiteRepository) Identity(ctx context.Context, scene, sender string) (any, bool, error) {
	return r.value(ctx, "SELECT value FROM config WHERE key=?", identityKey(scene, sender))
}
func identityKey(scene, sender string) string { return "identity:" + scene + ":" + sender }
func (r *SQLiteRepository) SaveIdentity(ctx context.Context, scene, sender string, value *jsjson.Object) error {
	raw, err := jsjson.Stringify(value)
	if err != nil {
		return err
	}
	key, err := jsjson.UTF8Text(identityKey(scene, sender))
	if err != nil {
		return err
	}
	return r.authority.WithWriteSession(ctx, r.main, func(session *recovery.WriteSession) error {
		// Store.set reads/parses the previous value inside its write transaction,
		// even for an ordinary identity key with no security-state side effects.
		rows, e := session.Query("SELECT value FROM config WHERE key=?", key)
		if e != nil {
			return e
		}
		if rows.Next() {
			var previous string
			e = rows.Scan(&previous)
			if e == nil {
				_, e = jsjson.Parse(previous)
			}
		}
		if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
			return e
		}
		if _, e = session.Exec("INSERT INTO config(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, raw); e != nil {
			return e
		}
		var hasProfiles bool
		pRows, pe := session.Query("SELECT 1 FROM sqlite_master WHERE type='table' AND name='scene_member_profiles'")
		if pe == nil {
			hasProfiles = pRows.Next()
			_ = pRows.Close()
		}
		if hasProfiles && value != nil {
			strField := func(k string) string {
				v, _ := value.Get(k)
				s, _ := v.(string)
				return strings.TrimSpace(s)
			}
			nowISO := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			_, _ = session.Exec(`
				INSERT INTO scene_member_profiles(scene_id, person_id, platform_user_id, display_name, avatar_url, raw_json, updated_at)
				VALUES(?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(scene_id, person_id) DO UPDATE SET
					platform_user_id = CASE WHEN excluded.platform_user_id != '' THEN excluded.platform_user_id ELSE scene_member_profiles.platform_user_id END,
					display_name = CASE WHEN excluded.display_name != '' THEN excluded.display_name ELSE scene_member_profiles.display_name END,
					avatar_url = CASE WHEN excluded.avatar_url != '' THEN excluded.avatar_url ELSE scene_member_profiles.avatar_url END,
					raw_json = excluded.raw_json,
					updated_at = excluded.updated_at
			`, scene, sender, strField("senderPlatformId"), strField("senderDisplayName"), strField("senderAvatarUrl"), raw, nowISO)
		}
		return nil
	})
}
