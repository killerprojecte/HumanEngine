package usageview

import (
	"database/sql"
	"time"
)

// UTC calendar days already include both archived and live usage. Read
// exactly those day keys; the two open edges must still come from events.
func dailyRange(q *Range) (string, []any) {
	first, last := q.Start[:10], q.End[:10]
	const midnight = "T00:00:00.000Z"
	if q.Start[10:] != midnight {
		day, _ := time.Parse(time.DateOnly, first)
		first = day.AddDate(0, 0, 1).Format(time.DateOnly)
	}
	args := []any{sql.Named("start", q.Start), sql.Named("end", q.End)}
	if first >= last {
		return selectAggregates + " FROM model_usage_events WHERE at>=@start AND at<@end" + aggregateByDay, args
	}
	args = append(args, sql.Named("first", first), sql.Named("last", last))
	return selectAggregates + ` FROM (
SELECT ` + rawUsageColumns + ` FROM model_usage WHERE day>=@first AND day<@last
UNION ALL SELECT ` + rawUsageColumns + ` FROM model_usage_events WHERE at>=@start AND at<@first||'T00:00:00.000Z'
UNION ALL SELECT ` + rawUsageColumns + ` FROM model_usage_events WHERE at>=@last||'T00:00:00.000Z' AND at<@end
)` + aggregateByDay, args
}

// Boundaries always use raw events, including a split hour after a partial
// backfill. Label only distinct UTC hours with pinned ICU. An empty label
// means that the slot crosses a date/hour/offset transition; the range index
// then selects just those events for per-instant bucketing.
func retainedRange(read readUsage, q *Range) (string, []any, error) {
	args := []any{sql.Named("start", q.Start), sql.Named("end", q.End)}
	day := "strftime('%Y-%m-%dT%H:00:00Z',at)"
	label := "strftime('%Y-%m-%dT%H:00:00Z',slot)"
	if q.Zone != "" {
		day = "usage_bucket(at,@zone,@bucket)"
		label = "usage_bucket(slot,@zone,'whole-'||@bucket)"
		args = append(args, sql.Named("zone", q.Zone), sql.Named("bucket", q.Bucket))
	}
	installed, err := read.exists("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='model_usage_hour_cursor')")
	if err != nil {
		return "", nil, err
	}
	raw := "SELECT " + day + " AS day," + rawUsageAfterDay + " FROM model_usage_events"
	if !installed {
		// Older, read-only Node stores have only the exact event stream.
		return selectAggregates + " FROM (" + raw + " WHERE at>=@start AND at<@end)" + aggregateByDay, args, nil
	}
	query := `WITH ready(start) AS MATERIALIZED (
SELECT CASE WHEN stamp='' THEN '' ELSE substr(stamp,1,13)||':59:59.999Z!' END FROM model_usage_hour_cursor
), slots AS (
SELECT slot FROM model_usage_hours
WHERE slot>=max(substr(@start,1,13),(SELECT start FROM ready)) AND slot<@end
UNION SELECT substr(at,1,13)||':00:00.000Z' FROM model_usage_events
WHERE at>=@start AND at<min(@end,(SELECT start FROM ready))
), labels AS MATERIALIZED (
SELECT slot, slot>=(SELECT start FROM ready) AS ready, CASE WHEN slot>=@start AND substr(slot,1,13)||':59:59.999Z'<@end THEN ` + label + ` ELSE '' END AS label FROM slots
)
` + selectAggregates + ` FROM (
SELECT label AS day,` + rawUsageAfterDay + ` FROM labels CROSS JOIN model_usage_hours USING(slot) WHERE ready AND label<>''
UNION ALL SELECT CASE WHEN label<>'' THEN label ELSE ` + day + ` END AS day,` + rawUsageAfterDay + ` FROM labels CROSS JOIN model_usage_events
WHERE (NOT ready OR label='') AND at>=max(slot,@start) AND at<min(substr(slot,1,13)||':59:59.999Z!',@end)
)` + aggregateByDay
	return query, args, nil
}
