package installation

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

const v2RelationalDDL = `
CREATE TABLE IF NOT EXISTS scene_member_profiles (
  scene_id TEXT NOT NULL,
  person_id TEXT NOT NULL,
  platform_user_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  avatar_url TEXT NOT NULL DEFAULT '',
  raw_json TEXT NOT NULL DEFAULT '{}',
  updated_at TEXT NOT NULL,
  PRIMARY KEY(scene_id, person_id)
);
CREATE INDEX IF NOT EXISTS idx_scene_member_profiles_name ON scene_member_profiles(scene_id, display_name);

CREATE TABLE IF NOT EXISTS social_person_bonds (
  scene_id TEXT NOT NULL,
  person_id TEXT NOT NULL,
  display_name TEXT NOT NULL DEFAULT '',
  familiarity REAL NOT NULL DEFAULT 0,
  warmth REAL NOT NULL DEFAULT 0,
  interaction_count INTEGER NOT NULL DEFAULT 0,
  recent_tone TEXT NOT NULL DEFAULT 'neutral',
  last_turn_id TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY(scene_id, person_id)
);
CREATE INDEX IF NOT EXISTS idx_social_bonds_familiarity ON social_person_bonds(scene_id, familiarity DESC, updated_at DESC);

CREATE TABLE IF NOT EXISTS social_open_loops (
  scene_id TEXT NOT NULL,
  loop_id TEXT NOT NULL,
  speaker_id TEXT NOT NULL DEFAULT '',
  source_message_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'open',
  summary TEXT NOT NULL,
  created_at TEXT NOT NULL,
  resolved_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(scene_id, loop_id)
);
CREATE INDEX IF NOT EXISTS idx_social_open_loops_msg ON social_open_loops(scene_id, source_message_id);
CREATE INDEX IF NOT EXISTS idx_social_open_loops_status ON social_open_loops(scene_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS social_episode_anchors (
  scene_id TEXT NOT NULL,
  anchor_seq INTEGER NOT NULL,
  summary TEXT NOT NULL,
  key_topics_json TEXT NOT NULL DEFAULT '[]',
  active_speakers_json TEXT NOT NULL DEFAULT '[]',
  source_messages_json TEXT NOT NULL DEFAULT '[]',
  covered_through_message_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY(scene_id, anchor_seq)
);
CREATE INDEX IF NOT EXISTS idx_social_anchors_latest ON social_episode_anchors(scene_id, anchor_seq DESC);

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

CREATE TABLE IF NOT EXISTS reply_trace_turns (
  turn_id TEXT PRIMARY KEY,
  scene_id TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT '',
  latest_message_id TEXT NOT NULL DEFAULT '',
  sent_at_ms INTEGER NOT NULL,
  decision_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_reply_trace_turns_scene ON reply_trace_turns(scene_id, sent_at_ms DESC);
CREATE INDEX IF NOT EXISTS idx_reply_trace_turns_expiry ON reply_trace_turns(sent_at_ms);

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

func splitIdentityConfigKey(key string) (sceneID, personID string, ok bool) {
	if !strings.HasPrefix(key, "identity:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(key, "identity:")
	if idx := strings.Index(rest, ":ob:u:"); idx > 0 {
		return rest[:idx], rest[idx+1:], true
	}
	idx := strings.LastIndex(rest, ":")
	if idx <= 0 || idx >= len(rest)-1 {
		return "", "", false
	}
	return rest[:idx], rest[idx+1:], true
}

func installV2RelationalSchemaAndMigrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, v2RelationalDDL); err != nil {
		return err
	}
	nowISO := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	return transaction(ctx, db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT key, value FROM config WHERE key LIKE 'identity:%'")
		if err != nil {
			return err
		}
		type idRow struct{ k, v string }
		var identities []idRow
		for rows.Next() {
			var r idRow
			if err = rows.Scan(&r.k, &r.v); err != nil {
				rows.Close()
				return err
			}
			identities = append(identities, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, item := range identities {
			sceneID, personID, ok := splitIdentityConfigKey(item.k)
			if !ok {
				continue
			}
			var parsed map[string]any
			if json.Unmarshal([]byte(item.v), &parsed) != nil || parsed == nil {
				continue
			}
			displayName, _ := parsed["senderDisplayName"].(string)
			platformID, _ := parsed["senderPlatformId"].(string)
			avatarURL, _ := parsed["senderAvatarUrl"].(string)
			if _, err = tx.ExecContext(ctx, `
				INSERT INTO scene_member_profiles(scene_id, person_id, platform_user_id, display_name, avatar_url, raw_json, updated_at)
				VALUES(?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(scene_id, person_id) DO NOTHING
			`, sceneID, personID, strings.TrimSpace(platformID), strings.TrimSpace(displayName), strings.TrimSpace(avatarURL), item.v, nowISO); err != nil {
				return err
			}
		}

		sRows, err := tx.QueryContext(ctx, "SELECT key, value FROM config WHERE key LIKE 'social.state:%'")
		if err != nil {
			return err
		}
		var socialBlobs []idRow
		for sRows.Next() {
			var r idRow
			if err = sRows.Scan(&r.k, &r.v); err != nil {
				sRows.Close()
				return err
			}
			socialBlobs = append(socialBlobs, r)
		}
		if err = sRows.Err(); err != nil {
			sRows.Close()
			return err
		}
		sRows.Close()

		for _, blob := range socialBlobs {
			sceneID := strings.TrimSpace(strings.TrimPrefix(blob.k, "social.state:"))
			if sceneID == "" {
				continue
			}
			var legacy struct {
				People []struct {
					PersonID          string  `json:"personId"`
					DisplayName       string  `json:"displayName"`
					Familiarity       float64 `json:"familiarity"`
					Warmth            float64 `json:"warmth"`
					InteractionCount  int64   `json:"interactionCount"`
					LastInteractionAt string  `json:"lastInteractionAt"`
					RecentTone        string  `json:"recentTone"`
				} `json:"people"`
				OpenLoops []struct {
					ID              string `json:"id"`
					SpeakerID       string `json:"speakerId"`
					Summary         string `json:"summary"`
					SourceMessageID string `json:"sourceMessageId"`
					CreatedAt       string `json:"createdAt"`
				} `json:"openLoops"`
				EpisodeAnchor *struct {
					Summary                 string   `json:"summary"`
					KeyTopics               []string `json:"keyTopics"`
					ActiveSpeakers          []string `json:"activeSpeakers"`
					SourceMessageIDs        []string `json:"sourceMessageIds"`
					CoveredThroughMessageID string   `json:"coveredThroughMessageId"`
					UpdatedAt               string   `json:"updatedAt"`
				} `json:"episodeAnchor"`
			}
			if json.Unmarshal([]byte(blob.v), &legacy) == nil {
				for _, p := range legacy.People {
					if strings.TrimSpace(p.PersonID) == "" {
						continue
					}
					updated := p.LastInteractionAt
					if updated == "" {
						updated = nowISO
					}
					tone := p.RecentTone
					if tone == "" {
						tone = "neutral"
					}
					if _, err = tx.ExecContext(ctx, `
						INSERT INTO social_person_bonds(scene_id, person_id, display_name, familiarity, warmth, interaction_count, recent_tone, last_turn_id, updated_at)
						VALUES(?, ?, ?, ?, ?, ?, ?, '', ?)
						ON CONFLICT(scene_id, person_id) DO NOTHING
					`, sceneID, p.PersonID, p.DisplayName, p.Familiarity, p.Warmth, p.InteractionCount, tone, updated); err != nil {
						return err
					}
				}
				for _, l := range legacy.OpenLoops {
					if strings.TrimSpace(l.ID) == "" || strings.TrimSpace(l.Summary) == "" {
						continue
					}
					created := l.CreatedAt
					if created == "" {
						created = nowISO
					}
					if _, err = tx.ExecContext(ctx, `
						INSERT INTO social_open_loops(scene_id, loop_id, speaker_id, source_message_id, status, summary, created_at, resolved_at)
						VALUES(?, ?, ?, ?, 'open', ?, ?, '')
						ON CONFLICT(scene_id, loop_id) DO NOTHING
					`, sceneID, l.ID, l.SpeakerID, l.SourceMessageID, l.Summary, created); err != nil {
						return err
					}
				}
				if a := legacy.EpisodeAnchor; a != nil && strings.TrimSpace(a.Summary) != "" {
					topicsRaw, _ := json.Marshal(a.KeyTopics)
					speakersRaw, _ := json.Marshal(a.ActiveSpeakers)
					sourcesRaw, _ := json.Marshal(a.SourceMessageIDs)
					created := a.UpdatedAt
					if created == "" {
						created = nowISO
					}
					if _, err = tx.ExecContext(ctx, `
						INSERT INTO social_episode_anchors(scene_id, anchor_seq, summary, key_topics_json, active_speakers_json, source_messages_json, covered_through_message_id, created_at)
						VALUES(?, 1, ?, ?, ?, ?, ?, ?)
						ON CONFLICT(scene_id, anchor_seq) DO NOTHING
					`, sceneID, a.Summary, string(topicsRaw), string(speakersRaw), string(sourcesRaw), a.CoveredThroughMessageID, created); err != nil {
						return err
					}
				}
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM config WHERE key=?", blob.k); err != nil {
				return err
			}
		}

		var hasReplyTraces bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='reply_traces')").Scan(&hasReplyTraces); err != nil {
			return err
		}
		if hasReplyTraces {
			rtRows, err := tx.QueryContext(ctx, "SELECT scene_id, message_id, sent_at_ms, decision_json FROM reply_traces")
			if err != nil {
				return err
			}
			type rtEntry struct {
				sceneID, msgID, raw string
				sentAtMS            int64
			}
			var traces []rtEntry
			for rtRows.Next() {
				var e rtEntry
				if err = rtRows.Scan(&e.sceneID, &e.msgID, &e.sentAtMS, &e.raw); err != nil {
					rtRows.Close()
					return err
				}
				traces = append(traces, e)
			}
			rtRows.Close()
			for _, t := range traces {
				var parsed struct {
					TurnID    string   `json:"turnId"`
					Status    string   `json:"status"`
					TargetIDs []string `json:"targetMessageIds"`
				}
				_ = json.Unmarshal([]byte(t.raw), &parsed)
				replyTo := ""
				if len(parsed.TargetIDs) > 0 {
					replyTo = parsed.TargetIDs[0]
				}
				if _, err = tx.ExecContext(ctx, `
					INSERT INTO message_relations_index(scene_id, message_id, sender_id, reply_to_message_id, turn_id, direction, status, sent_at_ms)
					VALUES(?, ?, 'bot', ?, ?, 'outbound', 'available', ?)
					ON CONFLICT(scene_id, message_id) DO NOTHING
				`, t.sceneID, t.msgID, replyTo, parsed.TurnID, t.sentAtMS); err != nil {
					return err
				}
				if parsed.TurnID != "" {
					if _, err = tx.ExecContext(ctx, `
						INSERT INTO reply_trace_turns(turn_id, scene_id, status, latest_message_id, sent_at_ms, decision_json)
						VALUES(?, ?, ?, ?, ?, ?)
						ON CONFLICT(turn_id) DO NOTHING
					`, parsed.TurnID, t.sceneID, parsed.Status, t.msgID, t.sentAtMS, t.raw); err != nil {
						return err
					}
				}
			}
		}

		if _, err = tx.ExecContext(ctx, `
			UPDATE message_relations_index
			SET status = 'recalled'
			WHERE EXISTS (
				SELECT 1 FROM recall_tombstones rt
				WHERE rt.scene_id = message_relations_index.scene_id
				  AND rt.message_id = message_relations_index.message_id
			)
		`); err != nil {
			return err
		}
		return nil
	})
}
