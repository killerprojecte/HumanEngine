package usageview

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsdate"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

type Store struct {
	Main  *sql.DB
	Dates *jsdate.Parser
}

func (s *Store) OwnedBy(db *sql.DB) bool { return s != nil && s.Main == db && s.Dates != nil }

type Result struct {
	Rows                          []any
	Incomplete, PlannerIncomplete bool
}

const aggregateByDay = " GROUP BY day,model_id,provider_id,api_model,CASE role WHEN 'thinker' THEN 'replyer' ELSE role END ORDER BY day DESC,model_id"

var allTimeSQL, selectAggregates, rawUsageColumns, rawUsageAfterDay, usageAliases = usageQuerySQL()

func usageQuerySQL() (string, string, string, string, []string) {
	const keys = "day,model_id,provider_id,api_model,role"
	totals := [][2]string{
		{"calls", "calls"}, {"input_tokens", "inputTokens"}, {"output_tokens", "outputTokens"},
		{"duration_ms", "durationMs"}, {"priced_calls", "pricedCalls"}, {"estimated_usd", "estimatedUsd"},
	}
	selectSQL := "SELECT day,model_id AS modelId,provider_id AS providerId,api_model AS apiModelName,CASE role WHEN 'thinker' THEN 'replyer' ELSE role END AS role"
	names := []string{"day", "modelId", "providerId", "apiModelName", "role"}
	raw := keys
	for _, pair := range append(totals, columns...) {
		raw += "," + pair[0]
		names = append(names, pair[1])
		selectSQL += ",SUM(" + pair[0] + ") AS " + pair[1]
	}
	return selectSQL + " FROM model_usage" + aggregateByDay, selectSQL, raw, strings.TrimPrefix(raw, "day,"), names
}

type usageRows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}
type readUsage func(string, ...any) (usageRows, error)

func (read readUsage) exists(statement string, args ...any) (bool, error) {
	rows, err := read(statement, args...)
	if err != nil {
		return false, err
	}
	if !rows.Next() {
		return false, errors.Join(sql.ErrNoRows, rows.Err(), rows.Close())
	}
	var ok bool
	err = rows.Scan(&ok)
	return ok, errors.Join(err, rows.Close())
}

func (s *Store) QueryOn(ctx context.Context, c *sql.Conn, q *Range) (Result, error) {
	if s == nil || s.Dates == nil || c == nil {
		return Result{Rows: []any{}}, errors.New("usage_reader_dependencies_invalid")
	}
	return readUsage(func(statement string, args ...any) (usageRows, error) { return c.QueryContext(ctx, statement, args...) }).page(q)
}

// QueryPrepared never exports raw rows from the guarded WAL snapshot.
// All names and values are owned by the result before publication.
func (s *Store) QueryPrepared(c *recovery.WorkingSetReadSession, q *Range) (Result, error) {
	return readUsage(func(statement string, args ...any) (usageRows, error) { return c.Query(statement, args...) }).page(q)
}

func (read readUsage) page(q *Range) (Result, error) {
	out := Result{Rows: []any{}}
	query := allTimeSQL
	args := []any{}
	if q != nil {
		omit := q.Bucket == "hour" || (q.Zone != "" && q.Zone != "UTC")
		if !omit && len(q.Start) == 24 && len(q.End) == 24 && (q.Zone == "" || q.Start[:4] >= "1000") {
			query, args = dailyRange(q)
		} else if omit {
			var err error
			query, args, err = retainedRange(read, q)
			if err != nil {
				return out, err
			}
		} else {
			// Keep the source's ISO expanded-year and ICU era semantics.
			day := "day"
			args = []any{sql.Named("start", q.Start), sql.Named("end", q.End)}
			if q.Zone != "" {
				day = "usage_bucket(at,@zone,'day') AS day"
				args = append(args, sql.Named("zone", q.Zone))
			}
			query = selectAggregates + " FROM (SELECT " + day + "," + rawUsageAfterDay + " FROM model_usage_events WHERE at >= @start AND at < @end UNION ALL SELECT " + rawUsageColumns + " FROM model_usage_history WHERE day >= substr(@start,1,10) AND day <= substr(@end,1,10) AND day || 'T00:00:00.000Z' >= @start AND strftime('%Y-%m-%dT00:00:00.000Z',day,'+1 day') <= @end)" + aggregateByDay
		}
		incomplete := `SELECT EXISTS(SELECT 1 FROM model_usage_history WHERE (@role IS NULL OR role = @role) AND day >= substr(@start,1,10) AND day <= substr(@end,1,10) AND day || 'T00:00:00.000Z' < @end AND strftime('%Y-%m-%dT00:00:00.000Z',day,'+1 day') > @start AND (@hour = 1 OR day || 'T00:00:00.000Z' < @start OR strftime('%Y-%m-%dT00:00:00.000Z',day,'+1 day') > @end) LIMIT 1)`
		for i, role := range []any{nil, "planner"} {
			missing, e := read.exists(incomplete, sql.Named("start", q.Start), sql.Named("end", q.End), sql.Named("role", role), sql.Named("hour", omit))
			if e != nil {
				return out, e
			}
			if i == 0 {
				out.Incomplete = missing
			} else {
				out.PlannerIncomplete = missing
			}
		}
	}
	rows, e := read(query, args...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	values := make([]any, len(usageAliases))
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if e = rows.Scan(dest...); e != nil {
			return out, e
		}
		row := new(jsjson.Object)
		for i, v := range values {
			switch n := v.(type) {
			case int64:
				v = float64(n)
			case []byte:
				v = string(n)
			}
			if e = row.Set(usageAliases[i], v); e != nil {
				return out, e
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, rows.Err()
}
