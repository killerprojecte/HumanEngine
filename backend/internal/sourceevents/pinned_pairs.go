package sourceevents

import (
	"errors"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

type SnapshotPair struct{ SceneID, MessageID string }

// PinnedAbsentRegistrations batches only absent heads. A head (including an
// invalid or duplicate one) must still be inspected by Registered.
func (v *View) PinnedAbsentRegistrations(pairs []SnapshotPair) (_ []SnapshotPair, err error) {
	if !v.stable || len(pairs) == 0 || len(pairs) > 192 {
		return nil, nil
	}
	exists, err := v.exists()
	if err != nil {
		return nil, err
	}
	valid := make([]SnapshotPair, 0, len(pairs))
	args := make([]any, 0, len(pairs)*2)
	for _, p := range pairs {
		if !identifier(p.SceneID) || !identifier(p.MessageID) {
			continue
		}
		if _, err := jsjson.UTF8Text(p.SceneID); err != nil {
			continue
		}
		if _, err := jsjson.UTF8Text(p.MessageID); err != nil {
			continue
		}
		valid = append(valid, p)
		args = append(args, p.SceneID, p.MessageID)
	}
	if len(valid) == 0 || !exists {
		return valid, nil
	}
	rows, err := v.query("WITH wanted(scene,id) AS (VALUES (?,?)"+strings.Repeat(",(?,?)", len(valid)-1)+
		") SELECT scene,id FROM wanted WHERE NOT EXISTS(SELECT 1 FROM source_event_heads AS h WHERE h.scene_id=wanted.scene AND h.message_id=wanted.id)", args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	out := make([]SnapshotPair, 0, len(valid))
	for rows.Next() {
		var p SnapshotPair
		if err := rows.Scan(&p.SceneID, &p.MessageID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
