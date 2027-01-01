// Package observabilitystore persists structured observability events into SQLite
// with monotonic seq numbers via a non-blocking async batch worker, supporting
// incremental afterSeq live tailing and historical multi-dimensional queries.
package observabilitystore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
)

const (
	RetentionDays = 7
	MaxEvents     = 50000
	queueCapacity = 2048
	flushBatch    = 64
)

const schemaDDL = `
CREATE TABLE IF NOT EXISTS observability_events (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  at TEXT NOT NULL,
  at_ms INTEGER NOT NULL,
  level TEXT NOT NULL,
  module TEXT NOT NULL,
  code TEXT NOT NULL,
  stage TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT '',
  scene_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  batch_id TEXT NOT NULL DEFAULT '',
  trace_id TEXT NOT NULL DEFAULT '',
  request_id TEXT NOT NULL DEFAULT '',
  duration_ms REAL,
  summary TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_obs_events_turn ON observability_events(turn_id, seq ASC) WHERE turn_id != '';
CREATE INDEX IF NOT EXISTS idx_obs_events_scene ON observability_events(scene_id, seq DESC) WHERE scene_id != '';
CREATE INDEX IF NOT EXISTS idx_obs_events_level ON observability_events(level, seq DESC);
CREATE INDEX IF NOT EXISTS idx_obs_events_at ON observability_events(at_ms DESC);
`

type Record struct {
	Seq        int64          `json:"seq"`
	ID         string         `json:"id"`
	At         string         `json:"at"`
	AtMS       int64          `json:"atMs"`
	Level      string         `json:"level"`
	Module     string         `json:"module"`
	Code       string         `json:"code"`
	Stage      string         `json:"stage,omitempty"`
	Status     string         `json:"status,omitempty"`
	SceneID    string         `json:"sceneId,omitempty"`
	TurnID     string         `json:"turnId,omitempty"`
	BatchID    string         `json:"batchId,omitempty"`
	TraceID    string         `json:"traceId,omitempty"`
	RequestID  string         `json:"requestId,omitempty"`
	DurationMS *float64       `json:"durationMs,omitempty"`
	Summary    string         `json:"summary,omitempty"`
	Log        map[string]any `json:"log"`
}

type Filter struct {
	AfterSeq  *int64
	BeforeSeq *int64
	SceneID   string
	TurnID    string
	BatchID   string
	Level     string
	Module    string
	Query     string
	Limit     int
}

type Page struct {
	Items     []Record `json:"items"`
	LatestSeq int64    `json:"latestSeq"`
	HasMore   bool     `json:"hasMore"`
}

type queuedEvent struct {
	id, at, level, module, code, stage, status   string
	sceneID, turnID, batchID, traceID, requestID string
	summary, payload                             string
	atMS                                         int64
	durationMS                                   *float64
}

type Store struct {
	db        *sql.DB
	now       func() time.Time
	mu        sync.Mutex
	closed    bool
	queue     chan queuedEvent
	done      chan struct{}
	closeOnce sync.Once
}

func Open(ctx context.Context, db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("observability_store_db_required")
	}
	if _, err := db.ExecContext(ctx, schemaDDL); err != nil {
		return nil, err
	}
	s := &Store{
		db:    db,
		now:   time.Now,
		queue: make(chan queuedEvent, queueCapacity),
		done:  make(chan struct{}),
	}
	go s.worker()
	return s, nil
}

func (s *Store) OwnedBy(db *sql.DB) bool { return s != nil && s.db == db }

func newEventUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *Store) Enqueue(event observability.Event) {
	if s == nil {
		return
	}
	at := event.At
	if at.IsZero() {
		at = s.now().UTC()
	} else {
		at = at.UTC()
	}
	id := event.ID
	if id == "" {
		id = newEventUUID()
	}
	level := event.Level
	if level == "" {
		level = "info"
	}
	status := ""
	summary := event.Message
	operation := ""
	var rootCause map[string]any
	if d := event.Diagnostic; d != nil {
		if d.Summary != "" {
			summary = d.Summary
		}
		status = d.Status
		operation = d.Operation
		if f := d.Failure; f != nil {
			rc := map[string]any{}
			if f.Code != "" {
				rc["errorCode"] = f.Code
			}
			if f.SystemCode != "" {
				rc["systemCode"] = f.SystemCode
			}
			if f.Detail != "" {
				rc["errorMessage"] = f.Detail
			}
			if f.HTTPStatus != 0 {
				rc["httpStatus"] = f.HTTPStatus
			}
			if f.Retryable != nil {
				rc["retryable"] = *f.Retryable
			}
			if len(rc) > 0 {
				rootCause = rc
			}
		}
	}
	atISO := at.Format("2006-01-02T15:04:05.000Z")
	payloadMap := map[string]any{
		"id":     id,
		"at":     atISO,
		"level":  level,
		"module": event.Module,
		"code":   event.Code,
	}
	if summary != "" {
		payloadMap["summary"] = summary
	}
	if operation != "" {
		payloadMap["operation"] = operation
	}
	if event.Stage != "" {
		payloadMap["stage"] = event.Stage
	}
	if status != "" {
		payloadMap["status"] = status
	}
	if event.SceneID != "" {
		payloadMap["sceneId"] = event.SceneID
	}
	if event.TurnID != "" {
		payloadMap["turnId"] = event.TurnID
	}
	if event.RequestID != "" {
		payloadMap["requestId"] = event.RequestID
	}
	if event.Diagnostic != nil && event.Diagnostic.Reference {
		payloadMap["outcomeSummary"] = true
	}
	var durPtr *float64
	if event.DurationMS > 0 {
		d := event.DurationMS
		durPtr = &d
		payloadMap["durationMs"] = d
	}
	if rootCause != nil {
		payloadMap["rootCause"] = rootCause
	}
	var batchID, traceID string
	for k, v := range event.Fields {
		if v == nil {
			continue
		}
		if _, exists := payloadMap[k]; !exists {
			payloadMap[k] = v
		}
		if k == "batchId" {
			batchID, _ = v.(string)
		} else if k == "traceId" {
			traceID, _ = v.(string)
		}
	}
	raw, err := json.Marshal(payloadMap)
	if err != nil {
		return
	}
	entry := queuedEvent{
		id:         id,
		at:         atISO,
		atMS:       at.UnixMilli(),
		level:      level,
		module:     event.Module,
		code:       event.Code,
		stage:      event.Stage,
		status:     status,
		sceneID:    event.SceneID,
		turnID:     event.TurnID,
		batchID:    batchID,
		traceID:    traceID,
		requestID:  event.RequestID,
		durationMS: durPtr,
		summary:    summary,
		payload:    string(raw),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.queue <- entry:
	default:
	}
}

func (s *Store) worker() {
	defer close(s.done)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	batch := make([]queuedEvent, 0, flushBatch)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			batch = batch[:0]
			return
		}
		txFailed := false
		for _, e := range batch {
			var dur any
			if e.durationMS != nil {
				dur = *e.durationMS
			}
			if _, execErr := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO observability_events(
					id, at, at_ms, level, module, code, stage, status,
					scene_id, turn_id, batch_id, trace_id, request_id, duration_ms, summary, payload_json
				) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			`, e.id, e.at, e.atMS, e.level, e.module, e.code, e.stage, e.status,
				e.sceneID, e.turnID, e.batchID, e.traceID, e.requestID, dur, e.summary, e.payload); execErr != nil {
				txFailed = true
				break
			}
		}
		if txFailed {
			_ = tx.Rollback()
		} else {
			_ = tx.Commit()
		}
		batch = batch[:0]
	}

	for {
		select {
		case item, ok := <-s.queue:
			if !ok {
				flush()
				return
			}
			batch = append(batch, item)
			if len(batch) >= flushBatch {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (s *Store) CloseAndWait(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		close(s.queue)
		s.mu.Unlock()
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return nil
	}
}

func (s *Store) PruneBatch(ctx context.Context) (bool, error) {
	if s == nil {
		return false, nil
	}
	cutoff := s.now().Add(-RetentionDays * 24 * time.Hour).UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var more bool
	for _, step := range []struct {
		where string
		arg   any
	}{
		{"at_ms < ? ORDER BY at_ms ASC", cutoff},
		{"seq <= (SELECT COALESCE(MAX(seq),0) FROM observability_events)-? ORDER BY seq ASC", MaxEvents},
	} {
		res, err := tx.ExecContext(ctx, "DELETE FROM observability_events WHERE seq IN (SELECT seq FROM observability_events WHERE "+step.where+" LIMIT 256)", step.arg)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		more = more || n == 256
	}
	return more, tx.Commit()
}

func QueryOn(ctx context.Context, conn *sql.Conn, f Filter) (Page, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	page := Page{Items: []Record{}}
	var hasTable bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='observability_events')").Scan(&hasTable); err != nil || !hasTable {
		return page, err
	}
	_ = conn.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM observability_events").Scan(&page.LatestSeq)

	clauses := []string{"1=1"}
	args := []any{}
	asc := false
	if f.AfterSeq != nil {
		clauses = append(clauses, "seq > ?")
		args = append(args, *f.AfterSeq)
		asc = true
	}
	if f.BeforeSeq != nil {
		clauses = append(clauses, "seq < ?")
		args = append(args, *f.BeforeSeq)
	}
	if f.SceneID != "" {
		clauses = append(clauses, "scene_id = ?")
		args = append(args, f.SceneID)
	}
	if f.TurnID != "" {
		clauses = append(clauses, "turn_id = ?")
		args = append(args, f.TurnID)
	}
	if f.BatchID != "" {
		clauses = append(clauses, "batch_id = ?")
		args = append(args, f.BatchID)
	}
	if f.Level != "" && f.Level != "all" {
		clauses = append(clauses, "level = ?")
		args = append(args, f.Level)
	}
	if f.Module != "" && f.Module != "*" {
		clauses = append(clauses, "module = ?")
		args = append(args, f.Module)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		clauses = append(clauses, "(LOWER(summary) LIKE ? OR LOWER(code) LIKE ? OR LOWER(module) LIKE ? OR LOWER(payload_json) LIKE ?)")
		args = append(args, like, like, like, like)
	}
	order := "seq DESC"
	if asc {
		order = "seq ASC"
	}
	args = append(args, limit+1)

	rows, err := conn.QueryContext(ctx, `
		SELECT seq, id, at, at_ms, level, module, code, stage, status,
		       scene_id, turn_id, batch_id, trace_id, request_id, duration_ms, summary, payload_json
		FROM observability_events
		WHERE `+strings.Join(clauses, " AND ")+`
		ORDER BY `+order+`
		LIMIT ?
	`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Record
		var payload string
		if err = rows.Scan(&r.Seq, &r.ID, &r.At, &r.AtMS, &r.Level, &r.Module, &r.Code, &r.Stage, &r.Status,
			&r.SceneID, &r.TurnID, &r.BatchID, &r.TraceID, &r.RequestID, &r.DurationMS, &r.Summary, &payload); err != nil {
			return page, err
		}
		r.Log = map[string]any{}
		_ = json.Unmarshal([]byte(payload), &r.Log)
		r.Log["seq"] = r.Seq
		page.Items = append(page.Items, r)
	}
	if err = rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
	}
	return page, nil
}
