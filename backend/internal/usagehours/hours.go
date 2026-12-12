// Package usagehours maintains an optional UTC-hour projection of the
// retained events. It never includes archived or legacy day totals.
package usagehours

import (
	"context"
	"database/sql"
	"strings"
)

const keys = "slot,model_id,provider_id,api_model,role"
const slot = "substr(at,1,13)||':00:00.000Z'"

// Install is called within the existing schema transaction. Old databases
// start with an empty projection and a high-water mark, not a blocking
// GROUP BY over all retained events. Ordinary SQLite triggers keep writers
// from earlier releases (including Node) coherent during a rollback.
func Install(ctx context.Context, tx *sql.Tx, extra []string) error {
	measures := append([]string{"calls", "input_tokens", "output_tokens", "duration_ms", "priced_calls", "estimated_usd"}, extra...)
	cols := strings.Join(measures, ",")
	values, plus, minus := []string{}, []string{}, []string{}
	for _, name := range measures {
		values = append(values, "NEW."+name)
		plus = append(plus, name+"="+name+"+excluded."+name)
		minus = append(minus, name+"="+name+"-OLD."+name)
	}
	newKey := "substr(NEW.at,1,13)||':00:00.000Z',NEW.model_id,NEW.provider_id,NEW.api_model,NEW.role"
	oldKey := strings.ReplaceAll(newKey, "NEW.", "OLD.")
	add := "INSERT INTO model_usage_hours(" + keys + "," + cols + ") SELECT " + newKey + "," + strings.Join(values, ",") +
		" FROM model_usage_hour_cursor WHERE (NEW.at,NEW.rowid)>=(stamp,sequence) ON CONFLICT(" + keys + ") DO UPDATE SET " + strings.Join(plus, ",") + ";"
	remove := "UPDATE model_usage_hours SET " + strings.Join(minus, ",") + " WHERE (" + keys + ")=(" + oldKey + ")" +
		" AND (OLD.at,OLD.rowid)>=(SELECT stamp,sequence FROM model_usage_hour_cursor);" +
		"DELETE FROM model_usage_hours WHERE (" + keys + ")=(" + oldKey + ") AND calls=0;"
	_, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS model_usage_hours AS SELECT `+slot+` AS slot,model_id,provider_id,api_model,role,`+cols+` FROM model_usage_events WHERE 0;
CREATE UNIQUE INDEX IF NOT EXISTS model_usage_hours_key ON model_usage_hours(`+keys+`);
CREATE TABLE IF NOT EXISTS model_usage_hour_cursor (id INTEGER PRIMARY KEY CHECK (id=1), stamp TEXT NOT NULL, sequence INTEGER NOT NULL);
INSERT OR IGNORE INTO model_usage_hour_cursor SELECT 1,coalesce(max(at)||'!',''),0 FROM model_usage_events;
CREATE TRIGGER IF NOT EXISTS model_usage_hour_insert AFTER INSERT ON model_usage_events BEGIN `+add+` END;
CREATE TRIGGER IF NOT EXISTS model_usage_hour_delete AFTER DELETE ON model_usage_events BEGIN `+remove+` END;
CREATE TRIGGER IF NOT EXISTS model_usage_hour_update AFTER UPDATE ON model_usage_events BEGIN `+remove+add+` END;
-- ROWID is only a tie breaker during a backfill batch. VACUUM can
-- renumber rows while offline; discard the single unfinished hour
-- on reopen and restart there, never replay a completed hour.
DELETE FROM model_usage_hours WHERE slot=(SELECT substr(stamp,1,13)||':00:00.000Z' FROM model_usage_hour_cursor WHERE sequence<>0);
UPDATE model_usage_hour_cursor SET stamp=substr(stamp,1,13)||':59:59.999Z!',sequence=0 WHERE sequence<>0;`)
	return err
}

// Backfill advances the cursor and its totals in the same writer transaction.
// Query readers use events for every hour not completely covered yet.
func Backfill(ctx context.Context, db *sql.DB, measures string, batch int) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE model_usage_hour_cursor SET sequence=sequence WHERE 0"); err != nil {
		return false, err
	}
	var stamp string
	var seq int64
	if err = tx.QueryRowContext(ctx, "SELECT stamp,sequence FROM model_usage_hour_cursor").Scan(&stamp, &seq); err != nil || stamp == "" {
		return false, err
	}
	var next string
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT at,rowid FROM model_usage_events WHERE (at,rowid)<(?,?) ORDER BY at DESC,rowid DESC LIMIT 1 OFFSET ?`, stamp, seq, batch-1).Scan(&next, &id)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	sums, updates := []string{}, []string{}
	for _, col := range strings.Split(measures, ",") {
		sums = append(sums, "sum("+col+")")
		updates = append(updates, col+"="+col+"+excluded."+col)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO model_usage_hours(`+keys+","+measures+`) SELECT `+slot+` AS slot,model_id,provider_id,api_model,role,`+
		strings.Join(sums, ",")+` FROM model_usage_events WHERE (at,rowid)>=(?,?) AND (at,rowid)<(?,?) GROUP BY `+keys+
		" ON CONFLICT("+keys+") DO UPDATE SET "+strings.Join(updates, ","), next, id, stamp, seq)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE model_usage_hour_cursor SET stamp=?,sequence=?", next, id); err != nil {
		return false, err
	}
	return next != "", tx.Commit()
}
