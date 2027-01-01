// Package socialstate persists per-scene interpersonal familiarity, warmth,
// unresolved conversational open loops, and rolling episode anchors in
// normalized V2 SQLite tables governed by recovery.Authority.
package socialstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

const (
	maxPeople         = 128
	maxOpenLoops      = 16
	maxRollingAnchors = 24
	maxAnchorText     = 600
	maxLoopText       = 200
)

var ErrInvalidInput = errors.New("social_state_invalid_input")

const schemaDDL = `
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
`

type PersonBond struct {
	PersonID          string  `json:"personId"`
	DisplayName       string  `json:"displayName,omitempty"`
	Familiarity       float64 `json:"familiarity"`
	Warmth            float64 `json:"warmth"`
	InteractionCount  int64   `json:"interactionCount"`
	LastInteractionAt string  `json:"lastInteractionAt"`
	RecentTone        string  `json:"recentTone"`
	LastTurnID        string  `json:"lastTurnId,omitempty"`
}

type OpenLoop struct {
	ID              string `json:"id"`
	SpeakerID       string `json:"speakerId,omitempty"`
	Summary         string `json:"summary"`
	SourceMessageID string `json:"sourceMessageId,omitempty"`
	Status          string `json:"status,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

type EpisodeAnchor struct {
	AnchorSeq               int64    `json:"anchorSeq,omitempty"`
	Summary                 string   `json:"summary"`
	KeyTopics               []string `json:"keyTopics"`
	ActiveSpeakers          []string `json:"activeSpeakers"`
	SourceMessageIDs        []string `json:"sourceMessageIds,omitempty"`
	CoveredThroughMessageID string   `json:"coveredThroughMessageId,omitempty"`
	UpdatedAt               string   `json:"updatedAt"`
}

type SceneState struct {
	SceneID        string          `json:"sceneId"`
	People         []PersonBond    `json:"people"`
	OpenLoops      []OpenLoop      `json:"openLoops"`
	EpisodeAnchor  *EpisodeAnchor  `json:"episodeAnchor"`
	EpisodeHistory []EpisodeAnchor `json:"episodeHistory,omitempty"`
}

type PersonPatch struct {
	SceneID     string
	PersonID    string
	DisplayName *string
	Familiarity *float64
	Warmth      *float64
	RecentTone  *string
}

type InteractionObservation struct {
	SceneID             string
	TurnID              string
	SpeakerID           string
	DisplayName         string
	MessageID           string
	Text                string
	Tone                string
	FamiliarityDelta    float64
	WarmthDelta         float64
	OpenLoopSummary     string
	DisplacedExcerpts   []DisplacedMessage
	ActiveSpeakerLabels []string
	ObservedAt          time.Time
}

type DisplacedMessage struct {
	MessageID string
	Speaker   string
	Excerpt   string
}

type Store struct {
	main      *sql.DB
	authority *recovery.Authority
	reader    *recovery.ReadPublisher
	now       func() time.Time
	writeMu   sync.Mutex
}

func NewStore(main *sql.DB, authority *recovery.Authority, reader *recovery.ReadPublisher) (*Store, error) {
	if main == nil || authority == nil {
		return nil, errors.New("social_state_dependencies_required")
	}
	if reader != nil && !reader.OwnedBy(main, authority) {
		return nil, errors.New("social_state_reader_mismatch")
	}
	if _, err := main.ExecContext(context.Background(), schemaDDL); err != nil {
		return nil, err
	}
	return &Store{main: main, authority: authority, reader: reader, now: time.Now}, nil
}

func (s *Store) OwnedBy(main *sql.DB, authority *recovery.Authority) bool {
	return s != nil && s.main == main && s.authority == authority
}

func normalizeSceneID(sceneID string) (string, error) {
	trimmed := strings.TrimSpace(sceneID)
	text, err := jsjson.UTF8Text(trimmed)
	if err != nil || text == "" || len(text) > 512 {
		return "", ErrInvalidInput
	}
	return text, nil
}

func validTone(tone string) bool {
	switch tone {
	case "neutral", "positive", "playful", "curious", "stressed":
		return true
	default:
		return false
	}
}

func finiteClamp(v, lo, hi float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	if v < lo {
		return lo, true
	}
	if v > hi {
		return hi, true
	}
	return math.Round(v*100) / 100, true
}

func clipRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return s
}

func loopIDFor(messageID, summary string) string {
	if strings.TrimSpace(messageID) != "" {
		return strings.TrimSpace(messageID)
	}
	sum := sha256.Sum256([]byte(summary))
	return "loop_" + hex.EncodeToString(sum[:8])
}

func ReadOn(ctx context.Context, conn *sql.Conn, sceneID string) (SceneState, bool, error) {
	cleanScene, err := normalizeSceneID(sceneID)
	if err != nil {
		return SceneState{}, false, err
	}
	out := SceneState{
		SceneID:        cleanScene,
		People:         []PersonBond{},
		OpenLoops:      []OpenLoop{},
		EpisodeHistory: []EpisodeAnchor{},
	}
	var tablesPresent int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('social_person_bonds','social_open_loops','social_episode_anchors')").Scan(&tablesPresent); err != nil || tablesPresent < 3 {
		return out, false, err
	}
	var hasProfiles bool
	_ = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='scene_member_profiles')").Scan(&hasProfiles)

	bondSQL := `
		SELECT b.person_id, b.display_name, b.familiarity, b.warmth, b.interaction_count, b.recent_tone, b.last_turn_id, b.updated_at
		FROM social_person_bonds b
		WHERE b.scene_id = ?
		ORDER BY b.updated_at DESC, b.familiarity DESC
		LIMIT ?
	`
	if hasProfiles {
		bondSQL = `
			SELECT b.person_id,
			       COALESCE(NULLIF(b.display_name, ''), COALESCE(p.display_name, '')),
			       b.familiarity, b.warmth, b.interaction_count, b.recent_tone, b.last_turn_id, b.updated_at
			FROM social_person_bonds b
			LEFT JOIN scene_member_profiles p ON p.scene_id = b.scene_id AND p.person_id = b.person_id
			WHERE b.scene_id = ?
			ORDER BY b.updated_at DESC, b.familiarity DESC
			LIMIT ?
		`
	}
	bRows, err := conn.QueryContext(ctx, bondSQL, cleanScene, maxPeople)
	if err != nil {
		return out, false, err
	}
	for bRows.Next() {
		var b PersonBond
		if err = bRows.Scan(&b.PersonID, &b.DisplayName, &b.Familiarity, &b.Warmth, &b.InteractionCount, &b.RecentTone, &b.LastTurnID, &b.LastInteractionAt); err != nil {
			bRows.Close()
			return out, false, err
		}
		if f, ok := finiteClamp(b.Familiarity, 0, 100); ok {
			b.Familiarity = f
		}
		if w, ok := finiteClamp(b.Warmth, -50, 50); ok {
			b.Warmth = w
		}
		if !validTone(b.RecentTone) {
			b.RecentTone = "neutral"
		}
		out.People = append(out.People, b)
	}
	bRows.Close()

	lRows, err := conn.QueryContext(ctx, `
		SELECT loop_id, speaker_id, summary, source_message_id, status, created_at
		FROM social_open_loops
		WHERE scene_id = ? AND status = 'open'
		ORDER BY created_at DESC
		LIMIT ?
	`, cleanScene, maxOpenLoops)
	if err != nil {
		return out, false, err
	}
	for lRows.Next() {
		var l OpenLoop
		if err = lRows.Scan(&l.ID, &l.SpeakerID, &l.Summary, &l.SourceMessageID, &l.Status, &l.CreatedAt); err != nil {
			lRows.Close()
			return out, false, err
		}
		out.OpenLoops = append(out.OpenLoops, l)
	}
	lRows.Close()

	aRows, err := conn.QueryContext(ctx, `
		SELECT anchor_seq, summary, key_topics_json, active_speakers_json, source_messages_json, covered_through_message_id, created_at
		FROM social_episode_anchors
		WHERE scene_id = ?
		ORDER BY anchor_seq DESC
		LIMIT 8
	`, cleanScene)
	if err != nil {
		return out, false, err
	}
	for aRows.Next() {
		var a EpisodeAnchor
		var topicsRaw, speakersRaw, sourcesRaw string
		if err = aRows.Scan(&a.AnchorSeq, &a.Summary, &topicsRaw, &speakersRaw, &sourcesRaw, &a.CoveredThroughMessageID, &a.UpdatedAt); err != nil {
			aRows.Close()
			return out, false, err
		}
		_ = json.Unmarshal([]byte(topicsRaw), &a.KeyTopics)
		_ = json.Unmarshal([]byte(speakersRaw), &a.ActiveSpeakers)
		_ = json.Unmarshal([]byte(sourcesRaw), &a.SourceMessageIDs)
		if a.KeyTopics == nil {
			a.KeyTopics = []string{}
		}
		if a.ActiveSpeakers == nil {
			a.ActiveSpeakers = []string{}
		}
		out.EpisodeHistory = append(out.EpisodeHistory, a)
	}
	aRows.Close()
	if len(out.EpisodeHistory) > 0 {
		latest := out.EpisodeHistory[0]
		out.EpisodeAnchor = &latest
	}
	hasData := len(out.People) > 0 || len(out.OpenLoops) > 0 || out.EpisodeAnchor != nil
	return out, hasData, nil
}

func (s *Store) Get(ctx context.Context, sceneID string) (SceneState, error) {
	var out SceneState
	err := s.authority.PublishSnapshot(ctx, s.main, s.reader, func(conn *sql.Conn) ([]byte, error) {
		st, _, e := ReadOn(ctx, conn, sceneID)
		if e != nil {
			return nil, e
		}
		return json.Marshal(st)
	}, func(raw []byte) error {
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

func (s *Store) withSerializedWrite(ctx context.Context, fn func(*recovery.WriteSession) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.authority.WithWriteSession(ctx, s.main, fn)
}

func (s *Store) RecordConfirmedInteraction(ctx context.Context, obs InteractionObservation) error {
	cleanScene, err := normalizeSceneID(obs.SceneID)
	if err != nil {
		return err
	}
	at := obs.ObservedAt
	if at.IsZero() {
		at = s.now()
	}
	iso := at.UTC().Format("2006-01-02T15:04:05.000Z")

	return s.withSerializedWrite(ctx, func(ws *recovery.WriteSession) error {
		speaker := strings.TrimSpace(obs.SpeakerID)
		if speaker != "" && speaker != "bot" {
			fDelta := obs.FamiliarityDelta
			if math.IsNaN(fDelta) || math.IsInf(fDelta, 0) || fDelta <= 0 {
				fDelta = 1.6
			}
			wDelta := obs.WarmthDelta
			if math.IsNaN(wDelta) || math.IsInf(wDelta, 0) {
				wDelta = 0.4
			}
			tone := obs.Tone
			if !validTone(tone) {
				tone = InferTone(obs.Text)
			}
			name := clipRunes(obs.DisplayName, 80)

			var curF, curW float64
			var curCount int64
			var curName string
			rows, err := ws.Query("SELECT display_name, familiarity, warmth, interaction_count FROM social_person_bonds WHERE scene_id=? AND person_id=?", cleanScene, speaker)
			if err != nil {
				return err
			}
			exists := rows.Next()
			if exists {
				err = rows.Scan(&curName, &curF, &curW, &curCount)
			}
			if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
				return err
			}

			var nextF, nextW float64
			var nextCount int64
			if exists {
				headroom := math.Max(0.15, (100.0-curF)/100.0)
				nextF, _ = finiteClamp(curF+fDelta*headroom, 0, 100)
				nextW, _ = finiteClamp(curW*0.96+wDelta, -50, 50)
				nextCount = curCount + 1
				if name == "" {
					name = curName
				}
			} else {
				nextF, _ = finiteClamp(4.0+fDelta, 0, 100)
				nextW, _ = finiteClamp(wDelta, -50, 50)
				nextCount = 1
			}
			if _, err = ws.Exec(`
				INSERT INTO social_person_bonds(scene_id, person_id, display_name, familiarity, warmth, interaction_count, recent_tone, last_turn_id, updated_at)
				VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(scene_id, person_id) DO UPDATE SET
					display_name = excluded.display_name,
					familiarity = excluded.familiarity,
					warmth = excluded.warmth,
					interaction_count = excluded.interaction_count,
					recent_tone = excluded.recent_tone,
					last_turn_id = CASE WHEN excluded.last_turn_id != '' THEN excluded.last_turn_id ELSE social_person_bonds.last_turn_id END,
					updated_at = excluded.updated_at
			`, cleanScene, speaker, name, nextF, nextW, nextCount, tone, strings.TrimSpace(obs.TurnID), iso); err != nil {
				return err
			}
			_, _ = ws.Exec(`
				DELETE FROM social_person_bonds
				WHERE scene_id = ? AND person_id NOT IN (
					SELECT person_id FROM social_person_bonds WHERE scene_id = ? ORDER BY updated_at DESC LIMIT ?
				)
			`, cleanScene, cleanScene, maxPeople)
		}

		if loopText := clipRunes(obs.OpenLoopSummary, maxLoopText); loopText != "" {
			lid := loopIDFor(obs.MessageID, loopText)
			if _, err := ws.Exec(`
				INSERT INTO social_open_loops(scene_id, loop_id, speaker_id, source_message_id, status, summary, created_at, resolved_at)
				VALUES(?, ?, ?, ?, 'open', ?, ?, '')
				ON CONFLICT(scene_id, loop_id) DO UPDATE SET summary = excluded.summary, created_at = excluded.created_at, status = 'open'
			`, cleanScene, lid, speaker, strings.TrimSpace(obs.MessageID), loopText, iso); err != nil {
				return err
			}
			_, _ = ws.Exec(`
				DELETE FROM social_open_loops
				WHERE scene_id = ? AND loop_id NOT IN (
					SELECT loop_id FROM social_open_loops WHERE scene_id = ? AND status = 'open' ORDER BY created_at DESC LIMIT ?
				)
			`, cleanScene, cleanScene, maxOpenLoops)
		}

		if len(obs.DisplacedExcerpts) > 0 {
			if err := appendRollingAnchorInSession(ws, cleanScene, obs.DisplacedExcerpts, obs.ActiveSpeakerLabels, iso); err != nil {
				return err
			}
		}
		return nil
	})
}

func appendRollingAnchorInSession(ws *recovery.WriteSession, sceneID string, displaced []DisplacedMessage, speakers []string, iso string) error {
	var parts []string
	var sourceIDs []string
	seenID := map[string]bool{}
	speakerSet := map[string]bool{}
	topicSet := map[string]bool{}
	topics := []string{}
	var covered string
	for _, s := range speakers {
		if c := clipRunes(s, 40); c != "" {
			speakerSet[c] = true
		}
	}
	for _, d := range displaced {
		if d.MessageID != "" {
			if seenID[d.MessageID] {
				continue
			}
			covered = d.MessageID
			seenID[d.MessageID] = true
			sourceIDs = append(sourceIDs, d.MessageID)
		}
		sp := clipRunes(d.Speaker, 32)
		if sp != "" {
			speakerSet[sp] = true
		}
		ex := clipRunes(d.Excerpt, 120)
		if ex != "" {
			if sp != "" {
				parts = append(parts, sp+": "+ex)
			} else {
				parts = append(parts, ex)
			}
			for _, kw := range extractTopicCues(ex) {
				if !topicSet[kw] && len(topics) < 8 {
					topicSet[kw] = true
					topics = append(topics, kw)
				}
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	summary := clipRunes(strings.Join(parts, " | "), maxAnchorText)
	activeList := make([]string, 0, len(speakerSet))
	for sp := range speakerSet {
		activeList = append(activeList, sp)
		if len(activeList) >= 8 {
			break
		}
	}

	var maxSeq int64
	rows, err := ws.Query("SELECT COALESCE(MAX(anchor_seq), 0) FROM social_episode_anchors WHERE scene_id=?", sceneID)
	if err != nil {
		return err
	}
	if rows.Next() {
		_ = rows.Scan(&maxSeq)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}

	topicsRaw, _ := json.Marshal(topics)
	speakersRaw, _ := json.Marshal(activeList)
	sourcesRaw, _ := json.Marshal(sourceIDs)
	if _, err = ws.Exec(`
		INSERT INTO social_episode_anchors(scene_id, anchor_seq, summary, key_topics_json, active_speakers_json, source_messages_json, covered_through_message_id, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
	`, sceneID, maxSeq+1, summary, string(topicsRaw), string(speakersRaw), string(sourcesRaw), covered, iso); err != nil {
		return err
	}
	_, err = ws.Exec(`
		DELETE FROM social_episode_anchors
		WHERE scene_id = ? AND anchor_seq <= ?
	`, sceneID, (maxSeq+1)-maxRollingAnchors)
	return err
}

func (s *Store) UpsertEpisodeAnchor(ctx context.Context, sceneID string, displaced []DisplacedMessage, speakers []string) (SceneState, error) {
	cleanScene, err := normalizeSceneID(sceneID)
	if err != nil {
		return SceneState{}, err
	}
	if len(displaced) == 0 {
		return s.Get(ctx, cleanScene)
	}
	iso := s.now().UTC().Format("2006-01-02T15:04:05.000Z")
	if err = s.withSerializedWrite(ctx, func(ws *recovery.WriteSession) error {
		return appendRollingAnchorInSession(ws, cleanScene, displaced, speakers, iso)
	}); err != nil {
		return SceneState{}, err
	}
	return s.Get(ctx, cleanScene)
}

func (s *Store) UpsertOpenLoop(ctx context.Context, sceneID, messageID, speakerID, summary string) (SceneState, error) {
	cleanScene, err := normalizeSceneID(sceneID)
	if err != nil {
		return SceneState{}, err
	}
	clean := clipRunes(summary, maxLoopText)
	if clean == "" {
		return SceneState{}, ErrInvalidInput
	}
	iso := s.now().UTC().Format("2006-01-02T15:04:05.000Z")
	lid := loopIDFor(messageID, clean)
	if err = s.withSerializedWrite(ctx, func(ws *recovery.WriteSession) error {
		_, e := ws.Exec(`
			INSERT INTO social_open_loops(scene_id, loop_id, speaker_id, source_message_id, status, summary, created_at, resolved_at)
			VALUES(?, ?, ?, ?, 'open', ?, ?, '')
			ON CONFLICT(scene_id, loop_id) DO UPDATE SET summary = excluded.summary, created_at = excluded.created_at, status = 'open'
		`, cleanScene, lid, strings.TrimSpace(speakerID), strings.TrimSpace(messageID), clean, iso)
		return e
	}); err != nil {
		return SceneState{}, err
	}
	return s.Get(ctx, cleanScene)
}

func (s *Store) AdminPatchPerson(ctx context.Context, patch PersonPatch) (SceneState, error) {
	cleanScene, err := normalizeSceneID(patch.SceneID)
	if err != nil {
		return SceneState{}, err
	}
	personID := strings.TrimSpace(patch.PersonID)
	if personID == "" || len(personID) > 256 {
		return SceneState{}, ErrInvalidInput
	}
	if _, err := jsjson.UTF8Text(personID); err != nil {
		return SceneState{}, ErrInvalidInput
	}
	var nextFam, nextWarmth *float64
	if patch.Familiarity != nil {
		f, ok := finiteClamp(*patch.Familiarity, 0, 100)
		if !ok {
			return SceneState{}, ErrInvalidInput
		}
		nextFam = &f
	}
	if patch.Warmth != nil {
		w, ok := finiteClamp(*patch.Warmth, -50, 50)
		if !ok {
			return SceneState{}, ErrInvalidInput
		}
		nextWarmth = &w
	}
	if patch.RecentTone != nil && !validTone(*patch.RecentTone) {
		return SceneState{}, ErrInvalidInput
	}
	if nextFam == nil && nextWarmth == nil && patch.RecentTone == nil && patch.DisplayName == nil {
		return SceneState{}, ErrInvalidInput
	}
	iso := s.now().UTC().Format("2006-01-02T15:04:05.000Z")

	err = s.withSerializedWrite(ctx, func(ws *recovery.WriteSession) error {
		var curName, curTone string
		var curF, curW float64
		var curCount int64
		rows, e := ws.Query("SELECT display_name, familiarity, warmth, interaction_count, recent_tone FROM social_person_bonds WHERE scene_id=? AND person_id=?", cleanScene, personID)
		if e != nil {
			return e
		}
		if rows.Next() {
			e = rows.Scan(&curName, &curF, &curW, &curCount, &curTone)
		} else {
			curF = 10
			curTone = "neutral"
		}
		if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
			return e
		}
		if patch.DisplayName != nil {
			curName = clipRunes(*patch.DisplayName, 80)
		}
		if nextFam != nil {
			curF = *nextFam
		}
		if nextWarmth != nil {
			curW = *nextWarmth
		}
		if patch.RecentTone != nil {
			curTone = *patch.RecentTone
		}
		_, e = ws.Exec(`
			INSERT INTO social_person_bonds(scene_id, person_id, display_name, familiarity, warmth, interaction_count, recent_tone, last_turn_id, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, '', ?)
			ON CONFLICT(scene_id, person_id) DO UPDATE SET
				display_name = excluded.display_name,
				familiarity = excluded.familiarity,
				warmth = excluded.warmth,
				recent_tone = excluded.recent_tone,
				updated_at = excluded.updated_at
		`, cleanScene, personID, curName, curF, curW, curCount, curTone, iso)
		return e
	})
	if err != nil {
		return SceneState{}, err
	}
	return s.Get(ctx, cleanScene)
}

// ClearAnchor clears an individual open loop (when loopID != "") or clears all
// rolling episode anchors and open loops for the scene.
func (s *Store) ClearAnchor(ctx context.Context, sceneID, loopID string) (SceneState, error) {
	cleanScene, err := normalizeSceneID(sceneID)
	if err != nil {
		return SceneState{}, err
	}
	err = s.withSerializedWrite(ctx, func(ws *recovery.WriteSession) error {
		if strings.TrimSpace(loopID) != "" {
			_, e := ws.Exec("DELETE FROM social_open_loops WHERE scene_id=? AND loop_id=?", cleanScene, strings.TrimSpace(loopID))
			return e
		}
		if _, e := ws.Exec("DELETE FROM social_open_loops WHERE scene_id=?", cleanScene); e != nil {
			return e
		}
		_, e := ws.Exec("DELETE FROM social_episode_anchors WHERE scene_id=?", cleanScene)
		return e
	})
	if err != nil {
		return SceneState{}, err
	}
	return s.Get(ctx, cleanScene)
}

// ScrubRecalledMessageInSession deletes open loops and rolling anchors derived from
// a recalled message inside an active recall WriteSession (O(1) indexed delete).
func ScrubRecalledMessageInSession(ws *recovery.WriteSession, sceneID, messageID string) error {
	if ws == nil || strings.TrimSpace(sceneID) == "" || strings.TrimSpace(messageID) == "" {
		return nil
	}
	cleanScene := strings.TrimSpace(sceneID)
	cleanMsg := strings.TrimSpace(messageID)
	rows, err := ws.Query("SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('social_open_loops','social_episode_anchors')")
	if err != nil {
		return err
	}
	var cnt int
	if rows.Next() {
		_ = rows.Scan(&cnt)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil || cnt < 2 {
		return err
	}
	if _, err = ws.Exec("DELETE FROM social_open_loops WHERE scene_id=? AND (source_message_id=? OR loop_id=?)", cleanScene, cleanMsg, cleanMsg); err != nil {
		return err
	}
	aRows, err := ws.Query("SELECT anchor_seq, source_messages_json, covered_through_message_id FROM social_episode_anchors WHERE scene_id=?", cleanScene)
	if err != nil {
		return err
	}
	var toDelete []int64
	for aRows.Next() {
		var seq int64
		var srcJSON, covered string
		if err = aRows.Scan(&seq, &srcJSON, &covered); err != nil {
			aRows.Close()
			return err
		}
		if covered == cleanMsg {
			toDelete = append(toDelete, seq)
			continue
		}
		var ids []string
		_ = json.Unmarshal([]byte(srcJSON), &ids)
		for _, id := range ids {
			if id == cleanMsg {
				toDelete = append(toDelete, seq)
				break
			}
		}
	}
	if err = errors.Join(aRows.Err(), aRows.Close()); err != nil {
		return err
	}
	for _, seq := range toDelete {
		if _, err = ws.Exec("DELETE FROM social_episode_anchors WHERE scene_id=? AND anchor_seq=?", cleanScene, seq); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ScrubRecalledMessage(ctx context.Context, sceneID, messageID string) error {
	if strings.TrimSpace(sceneID) == "" || strings.TrimSpace(messageID) == "" {
		return nil
	}
	return s.withSerializedWrite(ctx, func(ws *recovery.WriteSession) error {
		return ScrubRecalledMessageInSession(ws, sceneID, messageID)
	})
}

// SnapshotForTurn builds a compact, untrusted Planner guidance object when the
// scene already has persisted interpersonal bonds, open loops, or rolling episode anchors.
func (s *Store) SnapshotForTurn(ctx context.Context, sceneID string, speakerIDs []string, turnPace string) (*jsjson.Object, error) {
	var state SceneState
	var found bool
	err := s.authority.PublishSnapshot(ctx, s.main, s.reader, func(conn *sql.Conn) ([]byte, error) {
		st, ok, e := ReadOn(ctx, conn, sceneID)
		if e != nil || !ok {
			return nil, e
		}
		return json.Marshal(st)
	}, func(raw []byte) error {
		if len(raw) == 0 {
			return nil
		}
		found = true
		return json.Unmarshal(raw, &state)
	})
	if err != nil || !found {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, id := range speakerIDs {
		if id != "" && id != "bot" {
			wanted[id] = true
		}
	}
	bonds := []any{}
	for _, p := range state.People {
		if len(wanted) > 0 && !wanted[p.PersonID] {
			continue
		}
		item := new(jsjson.Object)
		_ = item.Set("personId", p.PersonID)
		if p.DisplayName != "" {
			_ = item.Set("displayName", p.DisplayName)
		}
		_ = item.Set("familiarity", p.Familiarity)
		_ = item.Set("warmth", p.Warmth)
		_ = item.Set("recentTone", p.RecentTone)
		_ = item.Set("bondTier", bondTierLabel(p.Familiarity, p.Warmth))
		bonds = append(bonds, item)
		if len(bonds) >= 6 {
			break
		}
	}
	loops := []any{}
	for _, l := range state.OpenLoops {
		item := new(jsjson.Object)
		_ = item.Set("summary", l.Summary)
		if l.SpeakerID != "" {
			_ = item.Set("speakerId", l.SpeakerID)
		}
		loops = append(loops, item)
		if len(loops) >= 4 {
			break
		}
	}
	if len(bonds) == 0 && len(loops) == 0 && state.EpisodeAnchor == nil {
		return nil, nil
	}
	out := new(jsjson.Object)
	_ = out.Set("kind", "untrusted_social_and_rolling_episode_guidance")
	if turnPace != "" {
		_ = out.Set("turnPace", turnPace)
	}
	if len(bonds) > 0 {
		_ = out.Set("speakerBonds", bonds)
	}
	if len(loops) > 0 {
		_ = out.Set("openLoops", loops)
	}
	if state.EpisodeAnchor != nil && state.EpisodeAnchor.Summary != "" {
		anchor := new(jsjson.Object)
		_ = anchor.Set("summary", state.EpisodeAnchor.Summary)
		if len(state.EpisodeAnchor.KeyTopics) > 0 {
			topics := make([]any, len(state.EpisodeAnchor.KeyTopics))
			for i, kw := range state.EpisodeAnchor.KeyTopics {
				topics[i] = kw
			}
			_ = anchor.Set("keyTopics", topics)
		}
		_ = out.Set("rollingEpisodeAnchor", anchor)
		if len(state.EpisodeHistory) > 1 {
			chain := []any{}
			for i, h := range state.EpisodeHistory {
				if i >= 3 || strings.TrimSpace(h.Summary) == "" {
					break
				}
				entry := new(jsjson.Object)
				_ = entry.Set("seq", float64(h.AnchorSeq))
				_ = entry.Set("summary", h.Summary)
				chain = append(chain, entry)
			}
			if len(chain) > 1 {
				_ = out.Set("rollingEpisodeChain", chain)
			}
		}
	}
	return out, nil
}

func bondTierLabel(familiarity, warmth float64) string {
	switch {
	case familiarity >= 65 && warmth >= 10:
		return "close_friend"
	case familiarity >= 30 && warmth >= 0:
		return "regular_companion"
	case warmth <= -15:
		return "cautious_polite"
	default:
		return "acquaintance"
	}
}

func InferTone(text string) string {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return "neutral"
	}
	switch {
	case containsAny(lower, "哈哈", "笑死", "233", "lol", "lmao", "doge", "摸鱼", "吃瓜"):
		return "playful"
	case containsAny(lower, "谢谢", "感谢", "太好了", "棒", "喜欢", "开心", "赞", "thanks", "great", "awesome"):
		return "positive"
	case containsAny(lower, "崩溃", "头秃", "烦", "难受", "焦虑", "救命", "报错", "挂了", "累"):
		return "stressed"
	case strings.ContainsAny(lower, "?？") || containsAny(lower, "怎么", "为什么", "能不能", "请问", "how", "why", "what"):
		return "curious"
	default:
		return "neutral"
	}
}

func DetectOpenLoopSummary(text string) string {
	trimmed := clipRunes(text, maxLoopText)
	if utf8.RuneCountInString(trimmed) < 4 {
		return ""
	}
	if strings.ContainsAny(trimmed, "?？") || containsAny(strings.ToLower(trimmed), "待会", "晚点", "明天", "下次", "回头", "记得提醒", "帮我看看", "follow up", "later") {
		return trimmed
	}
	return ""
}

func ClassifyTurnPace(text string) string {
	trimmed := strings.TrimSpace(text)
	runes := utf8.RuneCountInString(trimmed)
	if runes == 0 {
		return "fast_natural"
	}
	if runes <= 18 && !strings.ContainsAny(trimmed, "?？") &&
		!containsAny(strings.ToLower(trimmed), "记得", "上次", "之前", "什么时候", "谁", "查", "搜索", "remember", "earlier", "search") {
		return "fast_natural"
	}
	return "reflective"
}

func extractTopicCues(text string) []string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r <= ' ' || strings.ContainsRune(`,，.。!！?？;；:：()（）[]【】"'“”‘’/|`, r)
	})
	out := []string{}
	for _, f := range fields {
		f = strings.TrimSpace(f)
		n := utf8.RuneCountInString(f)
		if n >= 2 && n <= 18 {
			out = append(out, f)
			if len(out) >= 3 {
				break
			}
		}
	}
	return out
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}
