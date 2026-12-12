// Package replytrace retains accepted decisions and delivery for confirmed bot replies.
package replytrace

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const retention = 24 * time.Hour

const schema = `
CREATE TABLE IF NOT EXISTS reply_traces (
  scene_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  sent_at_ms INTEGER NOT NULL,
  decision_json TEXT NOT NULL,
  PRIMARY KEY(scene_id, message_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS reply_traces_expiry ON reply_traces(sent_at_ms);`

type Step struct {
	Stage      string   `json:"stage"`
	Status     string   `json:"status"`
	ModelID    string   `json:"modelId,omitempty"`
	DurationMS int64    `json:"durationMs"`
	Tools      []string `json:"tools,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Results    *int     `json:"results,omitempty"`
}

type Delivery struct {
	MessageID string `json:"messageId"`
	SentAtMS  int64  `json:"sentAtMs"`
}

type Participation struct {
	Action     string `json:"action"`
	ReasonCode string `json:"reasonCode"`
}

type Fact struct {
	Text        string   `json:"text"`
	EvidenceIDs []string `json:"evidenceIds"`
}

type Plan struct {
	Strategy        string   `json:"strategy"`
	Constraints     []string `json:"constraints,omitempty"`
	Facts           []Fact   `json:"facts,omitempty"`
	ExpressionGoals []string `json:"expressionGoals,omitempty"`
}

type Trace struct {
	SceneID       string         `json:"sceneId"`
	TurnID        string         `json:"turnId"`
	Status        string         `json:"status"`
	Reason        string         `json:"reason"`
	Action        string         `json:"action,omitempty"`
	Counts        map[string]int `json:"counts,omitempty"`
	FailureCode   string         `json:"failureCode,omitempty"`
	DeliveryTool  string         `json:"deliveryTool,omitempty"`
	TargetIDs     []string       `json:"targetMessageIds,omitempty"`
	Participation *Participation `json:"participation,omitempty"`
	Plan          *Plan          `json:"plan,omitempty"`
	ContextIDs    []string       `json:"contextMessageIds,omitempty"`
	Steps         []Step         `json:"steps"`
	Deliveries    []Delivery     `json:"deliveries"`
}

type Store struct {
	db   *sql.DB
	now  func() time.Time
	wake func()
}

func Open(ctx context.Context, db *sql.DB) (*Store, error) {
	return OpenManaged(ctx, db, nil)
}

// OpenManaged is paired with the application's existing retention worker,
// which requests an initial sweep on startup. A non-nil wake must enqueue
// without blocking. Standalone callers retain synchronous expiry.
func OpenManaged(ctx context.Context, db *sql.DB, wake func()) (*Store, error) {
	store := &Store{db: db, now: time.Now, wake: wake}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, err
	}
	if wake == nil {
		if _, err := db.ExecContext(ctx, "DELETE FROM reply_traces WHERE sent_at_ms <= ?", store.cutoff()); err != nil {
			return nil, err
		}
	}
	return store, nil
}

func (s *Store) cutoff() int64 { return s.now().Add(-retention).UnixMilli() }

func (s *Store) OwnedBy(db *sql.DB) bool { return s.db == db }

func (s *Store) Record(ctx context.Context, trace Trace) error {
	raw, err := json.Marshal(trace)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoff := s.cutoff()
	for _, delivery := range trace.Deliveries {
		if delivery.SentAtMS <= cutoff {
			continue
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO reply_traces(scene_id,message_id,sent_at_ms,decision_json) VALUES (?,?,?,?)
			ON CONFLICT(scene_id,message_id) DO UPDATE SET sent_at_ms=excluded.sent_at_ms,decision_json=excluded.decision_json
			WHERE excluded.sent_at_ms >= reply_traces.sent_at_ms`, trace.SceneID, delivery.MessageID, delivery.SentAtMS, string(raw))
		if err != nil {
			return err
		}
	}
	var more bool
	if s.wake == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM reply_traces WHERE sent_at_ms <= ?", cutoff)
	} else {
		more, err = prune(ctx, tx, cutoff, 16)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && more {
		s.wake()
	}
	return err
}

// The primary key is a pair on a WITHOUT ROWID table. The existing expiry
// index orders candidates by time and includes both columns. Releasing W
// between batches keeps an idle day's cleanup off the next reply.
func prune(ctx context.Context, tx *sql.Tx, cutoff, batch int64) (bool, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM reply_traces WHERE (scene_id,message_id) IN (
  SELECT scene_id,message_id FROM reply_traces WHERE sent_at_ms <= ? ORDER BY sent_at_ms LIMIT ?
 )`, cutoff, batch)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == batch, err
}

// PruneBatch only deletes already-invisible rows. ReadOn applies the exact
// 24-hour cutoff independently, including during shutdown and restart.
func (s *Store) PruneBatch(ctx context.Context) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	more, err := prune(ctx, tx, s.cutoff(), 128)
	if err != nil {
		return false, err
	}
	return more, tx.Commit()
}

// ReadOn uses the application's already-pinned publication connection.
func (s *Store) ReadOn(ctx context.Context, conn *sql.Conn, sceneID, messageID string) ([]byte, error) {
	var raw []byte
	err := conn.QueryRowContext(ctx, "SELECT decision_json FROM reply_traces WHERE scene_id=? AND message_id=? AND sent_at_ms>?", sceneID, messageID, s.cutoff()).Scan(&raw)
	return raw, err
}
