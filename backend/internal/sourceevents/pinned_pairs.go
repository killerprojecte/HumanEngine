package sourceevents

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
)

type SnapshotPair struct{ SceneID, MessageID string }

type pinnedSourcePair struct {
	head         *Head
	revisionRaw  sql.NullString
	sameRevision bool
	revoked      bool
}

// PrimePinnedSourcePairs gathers the raw rows needed by Registered and Current
// in one read of the same WAL transaction. An unrecognized row shape, duplicate
// or error does not become a memoized absence: use the original checked query.
// This is ephemeral I/O prefetch, not an authority or time cache.
func (v *View) PrimePinnedSourcePairs(pairs []SnapshotPair) (err error) {
	v.pinnedPairs = nil
	if !v.stable || len(pairs) == 0 || len(pairs) > 192 {
		return nil
	}
	exists, err := v.exists()
	if err != nil {
		return err
	}
	args := make([]any, 0, len(pairs)*2)
	result := make(map[SnapshotPair]pinnedSourcePair, len(pairs))
	seen := make(map[SnapshotPair]bool, len(pairs))
	for _, p := range pairs {
		if seen[p] || !identifier(p.SceneID) || !identifier(p.MessageID) {
			continue
		}
		if _, err := jsjson.UTF8Text(p.SceneID); err != nil {
			continue
		}
		if _, err := jsjson.UTF8Text(p.MessageID); err != nil {
			continue
		}
		seen[p] = true
		result[p] = pinnedSourcePair{}
		if exists {
			args = append(args, p.SceneID, p.MessageID)
		}
	}
	if len(args) == 0 {
		v.pinnedPairs = result
		return nil
	}

	rows, err := v.query("WITH wanted(scene,id) AS (VALUES (?,?)"+strings.Repeat(",(?,?)", len(args)/2-1)+
		`) SELECT wanted.scene,wanted.id,h.identity_key,h.event_id,h.value,
		    CASE WHEN json_valid(h.value) THEN json_extract(h.value,'$.metadata.ref.revision') END,r.event_id IS NOT NULL,r.value,
		    EXISTS(SELECT 1 FROM source_event_tombstones AS t WHERE t.scene_id=wanted.scene AND t.message_id=wanted.id)
		    FROM wanted JOIN source_event_heads AS h ON h.scene_id=wanted.scene AND h.message_id=wanted.id
		    LEFT JOIN source_event_revisions AS r ON r.event_id=h.event_id
		      AND r.revision=CASE WHEN json_valid(h.value) THEN json_extract(h.value,'$.metadata.ref.revision') END`, args...)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, rows.Close())
		if err == nil {
			v.pinnedPairs = result
		}
	}()
	clear(seen)
	rawBytes := 0
	for rows.Next() {
		var p SnapshotPair
		var key, event, raw, revData sql.NullString
		var rev sql.NullInt64
		var hasRevision, revoked bool
		if err := rows.Scan(&p.SceneID, &p.MessageID, &key, &event, &raw, &rev, &hasRevision, &revData, &revoked); err != nil {
			return err
		}
		// An actual head defeats the default absence even if we cannot
		// safely reuse this row. Duplicate heads must take the old path.
		delete(result, p)
		if seen[p] {
			continue
		}
		seen[p] = true
		rawBytes += len(raw.String) + len(revData.String)
		if rawBytes > 2<<20 {
			clear(result)
			return nil
		}
		value, e := jsjson.Parse(raw.String)
		if e != nil || !key.Valid || !raw.Valid || !event.Valid || !rev.Valid || (hasRevision && !revData.Valid) {
			continue
		}
		head, e := ParseHead(value)
		if e != nil || head.Metadata.Identity.SceneID != p.SceneID || head.Metadata.Identity.MessageID != p.MessageID {
			continue
		}
		identity, e := IdentityKey(head.Metadata.Identity)
		if e != nil || identity != key.String || head.Metadata.Ref.EventID != event.String || head.Metadata.Ref.Revision != rev.Int64 {
			continue
		}
		pair := pinnedSourcePair{head: &head, revisionRaw: revData, revoked: revoked}
		if revData.Valid && exactIngressRevision(raw.String, revData.String) {
			pair.sameRevision = true
			pair.revisionRaw = sql.NullString{}
		}
		result[p] = pair
	}
	return rows.Err()
}

// For a canonical unedited head, the immutable revision is normally the
// exact metadata object already validated by ParseHead. Check the entire
// envelope and that the embedded bytes are one standalone JSON value:
// a prefix alone could match a corrupt revision spilling into head fields.
// Other encodings still use the ordinary revision parser.
func exactIngressRevision(head, revision string) bool {
	body, ok := strings.CutPrefix(head, `{"metadata":`)
	if !ok {
		return false
	}
	suffix, ok := strings.CutPrefix(body, revision)
	return ok && suffix == `,"sequence":null,"orderMode":null,"deleted":false}` && json.Valid([]byte(revision))
}
