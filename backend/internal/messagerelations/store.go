// Package messagerelations maintains the privacy-safe topological skeleton of
// inbound, quoted, recalled, and bot-sent messages (never storing message text).
package messagerelations

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const RetentionDays = 30

const schemaDDL = `
CREATE TABLE IF NOT EXISTS message_relations_index (
  scene_id TEXT NOT NULL,
  message_id TEXT NOT NULL,
  sender_id TEXT NOT NULL DEFAULT '',
  reply_to_message_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  direction TEXT NOT NULL DEFAULT 'inbound',
  status TEXT NOT NULL DEFAULT 'available',
  sent_at_ms INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(scene_id, message_id)
);
CREATE INDEX IF NOT EXISTS idx_msg_rel_reply_to ON message_relations_index(scene_id, reply_to_message_id) WHERE reply_to_message_id != '';
CREATE INDEX IF NOT EXISTS idx_msg_rel_turn ON message_relations_index(turn_id) WHERE turn_id != '';
CREATE INDEX IF NOT EXISTS idx_msg_rel_scene_time ON message_relations_index(scene_id, sent_at_ms DESC);
`

type Row struct {
	SceneID           string `json:"sceneId"`
	MessageID         string `json:"messageId"`
	SenderID          string `json:"senderId"`
	SenderDisplayName string `json:"senderDisplayName,omitempty"`
	ReplyToMessageID  string `json:"replyToMessageId,omitempty"`
	TurnID            string `json:"turnId,omitempty"`
	Direction         string `json:"direction"`
	Status            string `json:"status"`
	SentAtMS          int64  `json:"sentAtMs"`
}

type DeliveryBinding struct {
	MessageID string
	SentAtMS  int64
}

type Neighborhood struct {
	SceneID      string `json:"sceneId"`
	MessageID    string `json:"messageId"`
	Item         *Row   `json:"item"`
	QuotedParent *Row   `json:"quotedParent,omitempty"`
	Replies      []Row  `json:"replies"`
	TurnID       string `json:"turnId,omitempty"`
	HasTrace     bool   `json:"hasTrace"`
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func Open(ctx context.Context, db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("message_relations_db_required")
	}
	if _, err := db.ExecContext(ctx, schemaDDL); err != nil {
		return nil, err
	}
	return &Store{db: db, now: time.Now}, nil
}

func (s *Store) OwnedBy(db *sql.DB) bool { return s != nil && s.db == db }

func (s *Store) RecordInbound(ctx context.Context, r Row) error {
	if strings.TrimSpace(r.SceneID) == "" || strings.TrimSpace(r.MessageID) == "" {
		return nil
	}
	if r.Direction == "" {
		r.Direction = "inbound"
	}
	if r.Status == "" {
		r.Status = "available"
	}
	if r.SentAtMS <= 0 {
		r.SentAtMS = s.now().UnixMilli()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO message_relations_index(scene_id, message_id, sender_id, reply_to_message_id, turn_id, direction, status, sent_at_ms)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scene_id, message_id) DO UPDATE SET
			sender_id = CASE WHEN excluded.sender_id != '' THEN excluded.sender_id ELSE message_relations_index.sender_id END,
			reply_to_message_id = CASE WHEN excluded.reply_to_message_id != '' THEN excluded.reply_to_message_id ELSE message_relations_index.reply_to_message_id END,
			turn_id = CASE WHEN excluded.turn_id != '' THEN excluded.turn_id ELSE message_relations_index.turn_id END,
			status = CASE WHEN message_relations_index.status = 'recalled' THEN 'recalled' ELSE excluded.status END,
			sent_at_ms = CASE WHEN excluded.sent_at_ms > 0 THEN excluded.sent_at_ms ELSE message_relations_index.sent_at_ms END
	`, r.SceneID, r.MessageID, r.SenderID, r.ReplyToMessageID, r.TurnID, r.Direction, r.Status, r.SentAtMS)
	return err
}

func (s *Store) BindTurnAndDeliveries(ctx context.Context, sceneID, turnID string, targetIDs []string, deliveries []DeliveryBinding) error {
	if strings.TrimSpace(sceneID) == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if turnID != "" {
		for _, targetID := range targetIDs {
			if targetID == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx, `
				INSERT INTO message_relations_index(scene_id, message_id, sender_id, reply_to_message_id, turn_id, direction, status, sent_at_ms)
				VALUES(?, ?, '', '', ?, 'inbound', 'available', ?)
				ON CONFLICT(scene_id, message_id) DO UPDATE SET turn_id = excluded.turn_id
			`, sceneID, targetID, turnID, s.now().UnixMilli()); err != nil {
				return err
			}
		}
	}
	replyTo := ""
	if len(targetIDs) > 0 {
		replyTo = targetIDs[0]
	}
	for _, d := range deliveries {
		if d.MessageID == "" {
			continue
		}
		at := d.SentAtMS
		if at <= 0 {
			at = s.now().UnixMilli()
		}
		if _, err = tx.ExecContext(ctx, `
			INSERT INTO message_relations_index(scene_id, message_id, sender_id, reply_to_message_id, turn_id, direction, status, sent_at_ms)
			VALUES(?, ?, 'bot', ?, ?, 'outbound', 'available', ?)
			ON CONFLICT(scene_id, message_id) DO UPDATE SET
				sender_id = 'bot',
				reply_to_message_id = CASE WHEN excluded.reply_to_message_id != '' THEN excluded.reply_to_message_id ELSE message_relations_index.reply_to_message_id END,
				turn_id = CASE WHEN excluded.turn_id != '' THEN excluded.turn_id ELSE message_relations_index.turn_id END,
				direction = 'outbound',
				sent_at_ms = excluded.sent_at_ms
		`, sceneID, d.MessageID, replyTo, turnID, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) PruneBatch(ctx context.Context) (bool, error) {
	cutoff := s.now().Add(-RetentionDays * 24 * time.Hour).UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		DELETE FROM message_relations_index
		WHERE (scene_id, message_id) IN (
			SELECT scene_id, message_id FROM message_relations_index
			WHERE sent_at_ms > 0 AND sent_at_ms < ?
			ORDER BY sent_at_ms ASC LIMIT 256
		)
	`, cutoff)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 256, tx.Commit()
}

func tableExistsOn(ctx context.Context, conn *sql.Conn, name string) bool {
	var ok bool
	_ = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", name).Scan(&ok)
	return ok
}

func ReadByTurnOn(ctx context.Context, conn *sql.Conn, turnID string) ([]Row, error) {
	out := []Row{}
	if strings.TrimSpace(turnID) == "" || !tableExistsOn(ctx, conn, "message_relations_index") {
		return out, nil
	}
	hasProfiles := tableExistsOn(ctx, conn, "scene_member_profiles")
	hasRecalls := tableExistsOn(ctx, conn, "recall_tombstones")
	nameExpr := "''"
	joinExpr := ""
	if hasProfiles {
		nameExpr = "COALESCE(p.display_name, '')"
		joinExpr = "LEFT JOIN scene_member_profiles p ON p.scene_id = m.scene_id AND p.person_id = m.sender_id"
	}
	statusExpr := "m.status"
	if hasRecalls {
		statusExpr = "CASE WHEN EXISTS(SELECT 1 FROM recall_tombstones rt WHERE rt.scene_id=m.scene_id AND rt.message_id=m.message_id) THEN 'recalled' ELSE m.status END"
	}
	rows, err := conn.QueryContext(ctx, "SELECT m.scene_id, m.message_id, m.sender_id, "+nameExpr+", m.reply_to_message_id, m.turn_id, m.direction, "+statusExpr+", m.sent_at_ms FROM message_relations_index m "+joinExpr+" WHERE m.turn_id = ? ORDER BY m.sent_at_ms ASC, m.direction ASC LIMIT 64", turnID)
	if err != nil {
		return out, nil
	}
	defer rows.Close()
	for rows.Next() {
		var r Row
		if err = rows.Scan(&r.SceneID, &r.MessageID, &r.SenderID, &r.SenderDisplayName, &r.ReplyToMessageID, &r.TurnID, &r.Direction, &r.Status, &r.SentAtMS); err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func ReadNeighborhoodOn(ctx context.Context, conn *sql.Conn, sceneID, messageID string) (Neighborhood, error) {
	n := Neighborhood{SceneID: sceneID, MessageID: messageID, Replies: []Row{}}
	if !tableExistsOn(ctx, conn, "message_relations_index") {
		return n, nil
	}
	hasProfiles := tableExistsOn(ctx, conn, "scene_member_profiles")
	hasRecalls := tableExistsOn(ctx, conn, "recall_tombstones")
	nameExpr := "''"
	joinExpr := ""
	if hasProfiles {
		nameExpr = "COALESCE(p.display_name, '')"
		joinExpr = "LEFT JOIN scene_member_profiles p ON p.scene_id = m.scene_id AND p.person_id = m.sender_id"
	}
	statusExpr := "m.status"
	if hasRecalls {
		statusExpr = "CASE WHEN EXISTS(SELECT 1 FROM recall_tombstones rt WHERE rt.scene_id=m.scene_id AND rt.message_id=m.message_id) THEN 'recalled' ELSE m.status END"
	}
	selectPrefix := "SELECT m.scene_id, m.message_id, m.sender_id, " + nameExpr + ", m.reply_to_message_id, m.turn_id, m.direction, " + statusExpr + ", m.sent_at_ms FROM message_relations_index m " + joinExpr

	readOne := func(msgID string) (*Row, error) {
		var r Row
		err := conn.QueryRowContext(ctx, selectPrefix+" WHERE m.scene_id = ? AND m.message_id = ?", sceneID, msgID).
			Scan(&r.SceneID, &r.MessageID, &r.SenderID, &r.SenderDisplayName, &r.ReplyToMessageID, &r.TurnID, &r.Direction, &r.Status, &r.SentAtMS)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &r, nil
	}

	item, err := readOne(messageID)
	if err != nil {
		return n, err
	}
	if item == nil && hasRecalls {
		var recalled bool
		_ = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM recall_tombstones WHERE scene_id=? AND message_id=?)", sceneID, messageID).Scan(&recalled)
		if recalled {
			item = &Row{SceneID: sceneID, MessageID: messageID, Status: "recalled", Direction: "inbound"}
		}
	}
	n.Item = item
	if item != nil {
		n.TurnID = item.TurnID
		if item.ReplyToMessageID != "" {
			n.QuotedParent, _ = readOne(item.ReplyToMessageID)
		}
	}

	rows, err := conn.QueryContext(ctx, selectPrefix+" WHERE m.scene_id = ? AND m.reply_to_message_id = ? ORDER BY m.sent_at_ms ASC LIMIT 32", sceneID, messageID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var r Row
			if rows.Scan(&r.SceneID, &r.MessageID, &r.SenderID, &r.SenderDisplayName, &r.ReplyToMessageID, &r.TurnID, &r.Direction, &r.Status, &r.SentAtMS) == nil {
				if n.TurnID == "" && r.TurnID != "" {
					n.TurnID = r.TurnID
				}
				n.Replies = append(n.Replies, r)
			}
		}
	}

	if n.TurnID != "" && tableExistsOn(ctx, conn, "reply_trace_turns") {
		_ = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reply_trace_turns WHERE turn_id=?)", n.TurnID).Scan(&n.HasTrace)
	}
	if !n.HasTrace && tableExistsOn(ctx, conn, "reply_traces") {
		_ = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM reply_traces WHERE scene_id=? AND message_id=?)", sceneID, messageID).Scan(&n.HasTrace)
	}
	return n, nil
}
