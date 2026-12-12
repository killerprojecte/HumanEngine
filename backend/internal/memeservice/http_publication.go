package memeservice

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"reflect"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

func (s *Service) OwnedBy(main *sql.DB, a *recovery.Authority) bool {
	return s != nil && s.main == main && s.authority == a
}

// PublishAsset rechecks the exact final asset before accepting immutable bytes.
// emit only enqueues; no socket/file/image/model work is allowed in this callback.
func (s *Service) PublishAsset(ctx context.Context, id string, expected *Object, body []byte, emit func([]byte) error) error {
	return s.publishAsset(ctx, id, expected, body, nil, emit)
}

// UpdateAndPublish and SetIncludedAndPublish never retry a committed write,
// including on cancellation or an ambiguous handoff to the HTTP owner.
func (s *Service) UpdateAndPublish(ctx context.Context, id string, patch *Object, emit func([]byte) error) error {
	var head recovery.Head
	asset, err := s.update(ctx, id, patch, &head)
	if err != nil {
		return err
	}
	return s.publishMutation(ctx, id, asset, head, emit)
}
func (s *Service) SetIncludedAndPublish(ctx context.Context, id string, included bool, emit func([]byte) error) error {
	var head recovery.Head
	asset, err := s.adminSetIncluded(ctx, id, included, &head)
	if err != nil {
		return err
	}
	return s.publishMutation(ctx, id, asset, head, emit)
}
func (s *Service) publishMutation(ctx context.Context, id string, asset *Object, head recovery.Head, emit func([]byte) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if asset == nil || str(get(asset, "id")) != id {
		return errors.New("meme_publication_changed")
	}
	body, err := jsjson.Marshal(asset)
	if err != nil {
		return err
	}
	return s.publishAsset(ctx, id, asset, body, &head, emit)
}

// RecordUsage only advances this integer and sets a UTC millisecond stamp.
// Never permit removals, malformed counters, clock rollback, or changes to
// other fields, including unknown fields and nested keys of the same name.
func onlyUsageAdvanced(before, after *Object) bool {
	const layout = "2006-01-02T15:04:05.000Z"
	old, ok := get(before, "usageCount").(float64)
	n, valid := get(after, "usageCount").(float64)
	if !ok || !valid || old < 0 || old != math.Trunc(old) || n <= old || n >= 1<<53 || n != math.Trunc(n) {
		return false
	}
	now := str(get(after, "lastUsedAt"))
	stamp, err := time.Parse(layout, now)
	if err != nil || stamp.Format(layout) != now {
		return false
	}
	if previous, exists := before.Get("lastUsedAt"); exists {
		earlier, err := time.Parse(layout, str(previous))
		if err != nil || earlier.Format(layout) != str(previous) || stamp.Before(earlier) {
			return false
		}
	}
	comparable := before.Clone()
	set(comparable, "usageCount", n)
	set(comparable, "lastUsedAt", now)
	return reflect.DeepEqual(comparable, after)
}

func (s *Service) publishAsset(ctx context.Context, id string, expected *Object, body []byte, issued *recovery.Head, emit func([]byte) error) error {
	return s.authority.Publish(ctx, s.main, func(c *sql.Conn) ([]byte, error) {
		var raw string
		e := c.QueryRowContext(ctx, "SELECT value FROM main.meme_assets WHERE id=?", id).Scan(&raw)
		if errors.Is(e, sql.ErrNoRows) {
			if expected == nil {
				return body, nil
			}
			return nil, errors.New("meme_publication_changed")
		}
		if e != nil {
			return nil, e
		}
		value, e := jsjson.Parse(raw)
		if e != nil {
			return nil, e
		}
		if reflect.DeepEqual(value, expected) {
			return body, nil
		}
		if issued == nil || !onlyUsageAdvanced(expected, obj(value)) {
			return nil, errors.New("meme_publication_changed")
		}
		// Relax only the stats-only mismatch. RecordUsage does not advance
		// the signed head; an intervening metadata ABA does. Exact matches
		// above keep their original behavior across unrelated signed writes.
		gate, err := recovery.ReadGate(ctx, c)
		if err != nil {
			return nil, err
		}
		if gate.Head != *issued {
			return nil, errors.New("meme_publication_changed")
		}
		// Return the full current row from this snapshot, never an old body.
		return jsjson.Marshal(value)
	}, emit)
}

// PublishPage reads, serializes and enqueues the bounded response from one
// owning publication snapshot. No intermediate page crosses a write boundary.
func (s *Service) PublishPage(ctx context.Context, o PageOptions, emit func([]byte) error) error {
	return s.authority.Publish(ctx, s.main, func(c *sql.Conn) ([]byte, error) {
		return ProjectAdminPage(ctx, c, o)
	}, emit)
}

// ProjectAdminPage uses the caller's existing publication snapshot.
func ProjectAdminPage(ctx context.Context, c *sql.Conn, o PageOptions) ([]byte, error) {
	page, err := readAdminPage(o, func(q string, args ...any) (assertions.Rows, error) { return c.QueryContext(ctx, q, args...) })
	if err != nil {
		return nil, err
	}
	items := make([]any, len(page.Items))
	for i, v := range page.Items {
		items[i] = v
	}
	return jsjson.Marshal(fields("items", items, "total", float64(page.Total), "page", page.Page, "pageSize", page.PageSize))
}
func (s *Service) AdminFile(ctx context.Context, id string) (*Object, []byte, error) {
	asset, e := s.AdminGet(ctx, id)
	if e != nil || asset == nil {
		return asset, nil, e
	}
	path, e := s.file(id, str(get(asset, "format")))
	if e != nil {
		return nil, nil, e
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, nil, e
	}
	return asset, b, nil
}

// AssetProjection retains the complete committed source identity behind a
// sanitized response. It is captured inside Intake's final owning transaction.
type AssetProjection struct {
	scene     string
	available bool
	owner     *Service
	asset     *Object
	witness   *recovery.ReadWitness
}
type projectionCaptureKey struct{}

func (s *Service) CaptureProjection(ctx context.Context, scene string, run func(context.Context) (*Object, error)) (*Object, *AssetProjection, error) {
	projection := &AssetProjection{owner: s, scene: scene}
	value, err := run(context.WithValue(ctx, projectionCaptureKey{}, projection))
	if err != nil {
		return nil, nil, err
	}
	if value != nil && !projection.available {
		return nil, nil, errors.New("meme_not_available")
	}
	if value != nil && projection.asset == nil {
		return nil, nil, errors.New("meme_projection_not_captured")
	}
	return value, projection, nil
}
func (s *Service) captureProjection(ctx context.Context, scope *scope, asset *Object) error {
	projection, _ := ctx.Value(projectionCaptureKey{}).(*AssetProjection)
	if projection == nil || projection.owner != s {
		return nil
	}
	var available bool
	witness, err := scope.ws.CaptureReadWitness(func() error {
		var e error
		available, e = scope.visible(Context{SceneID: projection.scene}, asset, false)
		return e
	})
	if err != nil {
		return err
	}
	projection.asset = copyObject(asset)
	projection.witness = witness
	projection.available = available
	return nil
}
func (s *Service) copyProjection(ctx context.Context, from *AssetProjection) {
	if target, _ := ctx.Value(projectionCaptureKey{}).(*AssetProjection); target != nil && target.owner == s && from != nil && from.owner == s {
		target.asset = copyObject(from.asset)
		target.witness = from.witness
		target.available = from.available && target.scene == from.scene
	}
}
func (s *Service) PublishProjection(ctx context.Context, p *AssetProjection, body []byte, emit func([]byte) error) error {
	if p == nil || p.owner != s || p.asset == nil || !p.available {
		return errors.New("meme_projection_invalid")
	}
	return s.authority.Publish(ctx, s.main, func(c *sql.Conn) ([]byte, error) {
		if p.witness == nil {
			return nil, errors.New("meme_projection_witness_required")
		}
		if err := p.witness.Verify(ctx, c); err != nil {
			return nil, err
		}
		var raw string
		if err := c.QueryRowContext(ctx, "SELECT value FROM main.meme_assets WHERE id=?", str(get(p.asset, "id"))).Scan(&raw); err != nil {
			return nil, err
		}
		value, err := jsjson.Parse(raw)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(value, p.asset) {
			return nil, errors.New("meme_publication_changed")
		}
		return body, nil
	}, emit)
}
