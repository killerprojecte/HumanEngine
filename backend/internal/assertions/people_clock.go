package assertions

import (
	"database/sql"
	"errors"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// PeopleClock pins distinct SQLite and Go clocks for one pure projection.
// Changes can only invalidate the answer; recovery still verifies the data.
type PeopleClock struct {
	scene, person                  string
	now                            func() int64
	goAt, goNext                   int64
	sqlAt, sqlNext                 float64
	hasNext, unknownGo, unknownSQL bool
}

// SQL can hide roots before CurrentApplicable ever sees them. Seek the next
// canonical edge for the scene; conservative for other profiles. Only unknown
// entries require a scan, restricted to the selected key. Resolve them at
// query time, never inside the index (SQLite accepts e.g. "now"). One SQLite
// step samples all boundaries and the selection clock at the same instant.
func peopleEdges(expr, path string) string {
	key := "(" + expr + ")"
	from := " FROM memories WHERE scope_key=?1 AND " + key + " IS NOT NULL AND " + key
	unknown := from + "=0 AND (?2='' OR person_id=?2)"
	date := "CASE WHEN json_valid(value) THEN julianday(json_extract(value,'" + path + "')) END"
	return ", EXISTS(SELECT 1" + unknown + "), (SELECT " + key + from + ">julianday('now') ORDER BY " + key + " LIMIT 1)" +
		", (SELECT MIN(CASE WHEN " + date + ">julianday('now') THEN " + date + " END)" + unknown + ")"
}

var peopleEdgesSQL = "SELECT julianday('now')" + peopleEdges(recovery.PeopleFromSQL, "$.validFrom") + peopleEdges(recovery.PeopleUntilSQL, "$.validUntil")

func (r *Reader) PinPeopleClock(scene, person string, now func() int64) error {
	if err := r.ready(); err != nil {
		return err
	}
	if r.guardClock == nil || r.clock != nil {
		return errors.New("assertion_people_clock_required")
	}
	if now == nil {
		now = func() int64 { return time.Now().UnixMilli() }
	}
	c := &PeopleClock{scene: scene, person: person, now: now}
	var fromUnknown, untilUnknown bool
	var from, until, legacyFrom, legacyUntil sql.NullFloat64
	found, err := r.one(peopleEdgesSQL, []any{"scene:" + scene, person}, &c.sqlAt, &fromUnknown, &from, &legacyFrom, &untilUnknown, &until, &legacyUntil)
	if err != nil {
		return err
	}
	if !found || !(c.sqlAt > 0) {
		return errors.New("assertion_people_clock_invalid")
	}
	c.unknownSQL = fromUnknown || untilUnknown
	for _, edge := range []sql.NullFloat64{from, until, legacyFrom, legacyUntil} {
		if edge.Valid && (c.sqlNext == 0 || edge.Float64 < c.sqlNext) {
			c.sqlNext = edge.Float64
		}
	}
	c.goAt = now()
	if err := r.guardClock(c.valid); err != nil {
		return err
	}
	r.clock = c
	return nil
}

func (r *Reader) PreparedPeopleClock() *PeopleClock { return r.clock }

func (c *PeopleClock) NowMillis() int64 { return c.goAt }

// Every evaluated comparison participates, including rejected proof alternatives
// and parents outside the original SQL key. Short-circuited work can only matter
// after a comparison we did evaluate has changed.
func (c *PeopleClock) Observe(ms int64, valid bool) {
	if !valid {
		c.unknownGo = true
		return
	}
	if ms > c.goAt && (!c.hasNext || ms < c.goNext) {
		c.goNext = ms
		c.hasNext = true
	}
}

func (c *PeopleClock) valid(sqlNow float64, final bool) bool {
	now := c.now()
	return (final || (!c.unknownSQL && !c.unknownGo)) &&
		sqlNow >= c.sqlAt && (c.sqlNext == 0 || sqlNow < c.sqlNext) &&
		now >= c.goAt && (!c.hasNext || now < c.goNext)
}
