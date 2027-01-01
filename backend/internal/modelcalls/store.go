// Package modelcalls persists model-attempt metadata and normalized turn/scene correlation, never message content.
package modelcalls

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

const RetentionDays = 30
const MaxRecords = 100000

const contextTableDDL = `
CREATE TABLE IF NOT EXISTS model_call_contexts (
  call_id INTEGER PRIMARY KEY,
  scene_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  batch_id TEXT NOT NULL DEFAULT '',
  trace_id TEXT NOT NULL DEFAULT '',
  stage TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_model_call_ctx_turn ON model_call_contexts(turn_id, call_id ASC) WHERE turn_id != '';
CREATE INDEX IF NOT EXISTS idx_model_call_ctx_scene ON model_call_contexts(scene_id, call_id DESC) WHERE scene_id != '';
`

type Usage struct {
	Known                                bool
	Input, Output, CacheRead, CacheWrite *float64
}

type Observation struct {
	At, ModelID, ProviderID, APIModel, Role, Event string
	Attempt                                        int
	Usage                                          *Usage
	DurationMS                                     float64
	TransportMode                                  string
	FirstTokenMS                                   *float64
	FirstTokenKind, FailureReason                  *string
	SceneID, TurnID, BatchID, TraceID, Stage       string
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func New(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func token(u *Usage, v *float64) any {
	if u == nil || !u.Known || v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 9007199254740991 || math.Trunc(*v) != *v {
		return nil
	}
	return *v
}

func (s *Store) Record(ctx context.Context, e Observation) error {
	if e.Role == "models" {
		return nil
	}
	if e.Role == "thinker" {
		e.Role = "replyer"
	}
	if e.APIModel == "" {
		e.APIModel = "unknown"
	}
	if e.TransportMode == "" {
		e.TransportMode = "unknown"
	}
	duration := e.DurationMS
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
		duration = 0
	}
	status := "failed"
	if e.Event == "model.completed" {
		status = "completed"
	}
	var input, output, read, write, first, kind any
	if e.Usage != nil {
		input = token(e.Usage, e.Usage.Input)
		output = token(e.Usage, e.Usage.Output)
		read = token(e.Usage, e.Usage.CacheRead)
		write = token(e.Usage, e.Usage.CacheWrite)
	}
	if e.TransportMode == "stream" {
		kind = e.FirstTokenKind
		if e.FirstTokenMS != nil && !math.IsNaN(*e.FirstTokenMS) && !math.IsInf(*e.FirstTokenMS, 0) && *e.FirstTokenMS >= 0 {
			first = *e.FirstTokenMS
		}
	}
	for _, value := range []*string{&e.At, &e.ModelID, &e.ProviderID, &e.APIModel, &e.Role} {
		normalized, err := jsjson.UTF8Text(*value)
		if err != nil {
			return err
		}
		*value = normalized
	}
	hasCtx := e.SceneID != "" || e.TurnID != "" || e.BatchID != "" || e.TraceID != "" || e.Stage != ""
	if hasCtx {
		_, _ = s.db.ExecContext(ctx, contextTableDDL)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO model_calls(at,model_id,provider_id,api_model,role,status,attempt,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,duration_ms,transport_mode,first_token_ms,first_token_kind,failure_reason) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, e.At, e.ModelID, e.ProviderID, e.APIModel, e.Role, status, e.Attempt, input, output, read, write, duration, e.TransportMode, first, kind, e.FailureReason)
	if err != nil {
		return err
	}
	if hasCtx {
		if callID, idErr := res.LastInsertId(); idErr == nil && callID > 0 {
			_, _ = tx.ExecContext(ctx, `INSERT OR REPLACE INTO model_call_contexts(call_id, scene_id, turn_id, batch_id, trace_id, stage) VALUES(?,?,?,?,?,?)`,
				callID, e.SceneID, e.TurnID, e.BatchID, e.TraceID, e.Stage)
		}
	}
	if _, err = s.prune(ctx, tx, 16); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) prune(ctx context.Context, tx *sql.Tx, batch int64) (bool, error) {
	var more bool
	for _, step := range []struct {
		where string
		arg   any
	}{
		{"at < ? ORDER BY at", s.cutoff()},
		{"id <= (SELECT MAX(id) FROM model_calls)-? ORDER BY id", MaxRecords},
	} {
		res, err := tx.ExecContext(ctx, "DELETE FROM model_calls WHERE id IN (SELECT id FROM model_calls WHERE "+step.where+" LIMIT ?)", step.arg, batch)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		more = more || n == batch
	}
	var hasCtxTable bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='model_call_contexts')").Scan(&hasCtxTable); err == nil && hasCtxTable {
		_, _ = tx.ExecContext(ctx, "DELETE FROM model_call_contexts WHERE call_id NOT IN (SELECT id FROM model_calls)")
	}
	return more, nil
}

func (s *Store) PruneBatch(ctx context.Context) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	more, err := s.prune(ctx, tx, 256)
	if err != nil {
		return false, err
	}
	return more, tx.Commit()
}

func (s *Store) cutoff() string {
	return s.now().UTC().Add(-RetentionDays * 24 * time.Hour).Format("2006-01-02T15:04:05.000Z")
}

type Query struct {
	Limit                    int
	BeforeID                 *int64
	Role, ModelID, Status    *string
	SceneID, TurnID, BatchID *string
}

type Row struct {
	ID              int64    `json:"id"`
	At              string   `json:"at"`
	ModelID         string   `json:"modelId"`
	ProviderID      string   `json:"providerId"`
	APIModel        string   `json:"apiModelName"`
	Role            string   `json:"role"`
	Status          string   `json:"status"`
	Attempt         int      `json:"attempt"`
	Input           *int64   `json:"inputTokens"`
	Output          *int64   `json:"outputTokens"`
	CacheRead       *int64   `json:"cacheReadInputTokens"`
	CacheWrite      *int64   `json:"cacheWriteInputTokens"`
	DurationMS      float64  `json:"durationMs"`
	TransportMode   string   `json:"transportMode"`
	FirstTokenMS    *float64 `json:"firstTokenMs"`
	FirstTokenKind  *string  `json:"firstTokenKind"`
	FailureReason   *string  `json:"failureReason"`
	TokensPerSecond *float64 `json:"tokensPerSecond"`
	SceneID         string   `json:"sceneId,omitempty"`
	TurnID          string   `json:"turnId,omitempty"`
	BatchID         string   `json:"batchId,omitempty"`
	TraceID         string   `json:"traceId,omitempty"`
	Stage           string   `json:"stage,omitempty"`
}

type Page struct {
	Items         []Row  `json:"items"`
	NextCursor    *int64 `json:"nextCursor"`
	RetentionDays int    `json:"retentionDays"`
	MaxRecords    int    `json:"maxRecords"`
}

func (q Query) Validate() error {
	if q.Limit < 1 || q.Limit > 100 {
		return errors.New("invalid_model_calls_limit")
	}
	if q.BeforeID != nil && (*q.BeforeID < 1 || *q.BeforeID > 9007199254740991) {
		return errors.New("invalid_model_calls_cursor")
	}
	if q.Role != nil {
		switch *q.Role {
		case "planner", "priority-planner", "replyer", "learning", "vision", "embedding":
		default:
			return errors.New("invalid_model_calls_role")
		}
	}
	if q.ModelID != nil {
		n, err := jsjson.UTF16Len(*q.ModelID)
		if err != nil || n > 200 {
			return errors.New("invalid_model_calls_model")
		}
	}
	if q.Status != nil && *q.Status != "completed" && *q.Status != "failed" {
		return errors.New("invalid_model_calls_status")
	}
	for _, opt := range []*string{q.SceneID, q.TurnID, q.BatchID} {
		if opt != nil {
			n, err := jsjson.UTF16Len(*opt)
			if err != nil || n > 512 {
				return errors.New("invalid_model_calls_filter")
			}
		}
	}
	return nil
}

// QueryOn uses the caller's actual publication snapshot, not another connection.
func (s *Store) QueryOn(ctx context.Context, conn *sql.Conn, q Query) (Page, error) {
	p := Page{Items: []Row{}, RetentionDays: RetentionDays, MaxRecords: MaxRecords}
	if err := q.Validate(); err != nil {
		return p, err
	}
	var hasCtxTable bool
	_ = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='model_call_contexts')").Scan(&hasCtxTable)

	clauses := []string{"mc.at >= ?", "mc.id > (SELECT MAX(id) FROM model_calls)-?"}
	args := []any{s.cutoff(), MaxRecords}
	for _, filter := range []struct {
		column string
		value  *string
	}{{"mc.role", q.Role}, {"mc.model_id", q.ModelID}, {"mc.status", q.Status}} {
		if filter.value != nil {
			clauses = append(clauses, filter.column+"=?")
			normalized, err := jsjson.UTF8Text(*filter.value)
			if err != nil {
				return p, err
			}
			args = append(args, normalized)
		}
	}
	if (q.SceneID != nil && *q.SceneID != "") || (q.TurnID != nil && *q.TurnID != "") || (q.BatchID != nil && *q.BatchID != "") {
		if !hasCtxTable {
			return p, nil
		}
		for _, filter := range []struct {
			column string
			value  *string
		}{{"ctx.scene_id", q.SceneID}, {"ctx.turn_id", q.TurnID}, {"ctx.batch_id", q.BatchID}} {
			if filter.value != nil && *filter.value != "" {
				clauses = append(clauses, filter.column+"=?")
				normalized, err := jsjson.UTF8Text(*filter.value)
				if err != nil {
					return p, err
				}
				args = append(args, normalized)
			}
		}
	}
	if q.BeforeID != nil {
		clauses = append(clauses, "mc.id < ?")
		args = append(args, *q.BeforeID)
	}
	args = append(args, q.Limit+1)

	joinSQL := ""
	ctxCols := "'', '', '', '', ''"
	if hasCtxTable {
		joinSQL = " LEFT JOIN model_call_contexts ctx ON ctx.call_id = mc.id "
		ctxCols = "COALESCE(ctx.scene_id,''), COALESCE(ctx.turn_id,''), COALESCE(ctx.batch_id,''), COALESCE(ctx.trace_id,''), COALESCE(ctx.stage,'')"
	}
	query := "SELECT mc.id,mc.at,mc.model_id,mc.provider_id,mc.api_model,mc.role,mc.status,mc.attempt,mc.input_tokens,mc.output_tokens,mc.cache_read_tokens,mc.cache_write_tokens,mc.duration_ms,mc.transport_mode,mc.first_token_ms,mc.first_token_kind,mc.failure_reason," + ctxCols + " FROM model_calls mc" + joinSQL + " WHERE " + strings.Join(clauses, " AND ") + " ORDER BY mc.id DESC LIMIT ?"

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Row
		if err = rows.Scan(&r.ID, &r.At, &r.ModelID, &r.ProviderID, &r.APIModel, &r.Role, &r.Status, &r.Attempt, &r.Input, &r.Output, &r.CacheRead, &r.CacheWrite, &r.DurationMS, &r.TransportMode, &r.FirstTokenMS, &r.FirstTokenKind, &r.FailureReason, &r.SceneID, &r.TurnID, &r.BatchID, &r.TraceID, &r.Stage); err != nil {
			return p, err
		}
		if len(p.Items) == q.Limit {
			id := p.Items[len(p.Items)-1].ID
			p.NextCursor = &id
			break
		}
		if r.Status == "completed" && r.Output != nil && r.DurationMS > 0 {
			n := float64(*r.Output) * 1000 / r.DurationMS
			r.TokensPerSecond = &n
		}
		p.Items = append(p.Items, r)
	}
	return p, rows.Err()
}

func (s *Store) OwnedBy(db *sql.DB) bool { return s != nil && s.db == db }
