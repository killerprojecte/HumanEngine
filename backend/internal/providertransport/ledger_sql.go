package providertransport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/killerprojecte/HumanEngine/backend/internal/externalcost"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"regexp"
	"time"
)

// SQLLedger owns transaction boundaries, not database readiness or recovery
// authority. The caller must supply an admitted operational database.
type SQLLedger struct {
	DB     *sql.DB
	BootID string
	Now    func() time.Time
}

var _ Ledger = (*SQLLedger)(nil)
var budgetIdentity = regexp.MustCompile(`^[a-zA-Z0-9_.:@/-]{1,160}$`)

func validBudgetID(s string) error {
	if !budgetIdentity.MatchString(s) {
		return errors.New("invalid_budget_identity")
	}
	for i := 0; i+2 < len(s); i++ {
		if s[i:i+3] == "://" {
			return errors.New("invalid_budget_identity")
		}
	}
	return nil
}
func budgetHash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func budgetObject(kv ...any) *jsjson.Object {
	o := new(jsjson.Object)
	for i := 0; i < len(kv); i += 2 {
		_ = o.Set(kv[i].(string), kv[i+1])
	}
	return o
}
func canonicalBudget(r Reservation) (string, error) {
	p := new(jsjson.Object)
	for k := range r.Prices {
		found := false
		for _, key := range budgetPriceKeys {
			if k == key {
				found = true
			}
		}
		if !found {
			return "", errors.New("invalid_budget_metadata")
		}
	}
	if e := budgetInteger(int64(r.Attempt)); e != nil {
		return "", e
	}
	if r.Attempt < 1 || (r.Lane != "foreground" && r.Lane != "realtime" && r.Lane != "maintenance") || (r.Operation != "complete" && r.Operation != "embedding") {
		return "", errors.New("invalid_budget_request")
	}
	for _, k := range budgetPriceKeys {
		if v, ok := r.Prices[k]; ok {
			if _, e := budgetRate(v); e != nil {
				return "", e
			}
			_ = p.Set(k, v)
		}
	}
	if r.Operation == "embedding" && r.Estimate.OutputUpperTokens != 0 {
		return "", errors.New("invalid_budget_estimate")
	}
	for _, s := range []string{r.ID, r.RequestID, r.ProviderID, r.ModelID, r.Estimate.EstimatorVersion, r.Estimate.ContractVersion} {
		if e := validBudgetID(s); e != nil {
			return "", e
		}
	}
	if r.TurnID != "" {
		if e := validBudgetID(r.TurnID); e != nil {
			return "", e
		}
	}
	categories := []any{}
	for _, s := range uniqueSorted(r.Estimate.InputCategories) {
		categories = append(categories, s)
	}
	e := r.Estimate
	estimate := budgetObject("source", e.Source, "estimatorVersion", e.EstimatorVersion, "contractVersion", e.ContractVersion, "enforceable", e.Enforceable, "inputUpperTokens", float64(e.InputUpperTokens), "outputUpperTokens", float64(e.OutputUpperTokens), "inputCategories", categories)
	o := budgetObject("id", r.ID, "requestId", r.RequestID, "attempt", float64(r.Attempt), "providerId", r.ProviderID, "modelId", r.ModelID, "operation", r.Operation, "lane", r.Lane)
	if r.TurnID != "" {
		_ = o.Set("turnId", r.TurnID)
	}
	_ = o.Set("estimate", estimate)
	_ = o.Set("prices", p)
	return jsjson.Stringify(o)
}
func validBudgetPolicy(p BudgetPolicy) error {
	if p.Mode != "" && p.Mode != "strict" && p.Mode != "best_effort" {
		return errors.New("invalid_budget_mode")
	}
	ns := []int64{p.DailyNanoUSD, p.MaxUnresolvedNanoUSD}
	for k, v := range p.LaneDailyNanoUSD {
		if k != "foreground" && k != "realtime" && k != "maintenance" {
			return errors.New("invalid_budget_metadata")
		}
		ns = append(ns, v)
	}
	for _, v := range []*int64{p.PerTurnNanoUSD, p.PerTurnTokens, p.PerTurnCalls} {
		if v != nil {
			ns = append(ns, *v)
		}
	}
	for _, n := range ns {
		if e := budgetInteger(n); e != nil {
			return e
		}
	}
	return nil
}
func policyJSON(p BudgetPolicy) string {
	o := budgetObject()
	if p.Mode != "" {
		_ = o.Set("mode", p.Mode)
	}
	_ = o.Set("dailyNanoUsd", float64(p.DailyNanoUSD))
	_ = o.Set("maxUnresolvedNanoUsd", float64(p.MaxUnresolvedNanoUSD))
	if p.LaneDailyNanoUSD != nil {
		lanes := new(jsjson.Object)
		for _, k := range []string{"foreground", "realtime", "maintenance"} {
			if v, ok := p.LaneDailyNanoUSD[k]; ok {
				_ = lanes.Set(k, float64(v))
			}
		}
		_ = o.Set("laneDailyNanoUsd", lanes)
	}
	for i, v := range []*int64{p.PerTurnNanoUSD, p.PerTurnTokens, p.PerTurnCalls} {
		if v != nil {
			_ = o.Set([]string{"perTurnNanoUsd", "perTurnTokens", "perTurnCalls"}[i], float64(*v))
		}
	}
	s, _ := jsjson.Stringify(o)
	return s
}
func (l *SQLLedger) at() string {
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	return now().UTC().Format("2006-01-02T15:04:05.000Z")
}
func (l *SQLLedger) transaction(ctx context.Context, fn func(*sql.Conn) error) (err error) {
	c, err := l.DB.Conn(ctx)
	if err != nil {
		return
	}
	defer c.Close()
	if _, err = c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return
	}
	defer c.ExecContext(context.Background(), "ROLLBACK")
	if err = fn(c); err != nil {
		return
	}
	_, err = c.ExecContext(ctx, "COMMIT")
	return
}
func NewSQLLedger(ctx context.Context, db *sql.DB, bootID string, now func() time.Time) (*SQLLedger, error) {
	if e := validBudgetID(bootID); e != nil {
		return nil, e
	}
	l := &SQLLedger{db, bootID, now}
	err := l.transaction(ctx, func(c *sql.Conn) error {
		_, e := c.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS budget_attempts(id TEXT PRIMARY KEY,payload_hash TEXT NOT NULL,payload TEXT NOT NULL,policy TEXT NOT NULL,boot_id TEXT NOT NULL,state TEXT NOT NULL,window_start TEXT NOT NULL,lane TEXT NOT NULL,turn_id TEXT,reserved_nano INTEGER NOT NULL,known_nano INTEGER NOT NULL,held_nano INTEGER NOT NULL,created_at TEXT NOT NULL,started_at TEXT,settled_at TEXT,usage TEXT,receipt_hash TEXT,overrun INTEGER NOT NULL DEFAULT 0,unbounded_exposure INTEGER NOT NULL DEFAULT 0); CREATE INDEX IF NOT EXISTS budget_window_idx ON budget_attempts(window_start,lane); CREATE INDEX IF NOT EXISTS budget_turn_idx ON budget_attempts(turn_id);CREATE TABLE IF NOT EXISTS budget_reconciliations(evidence_id TEXT PRIMARY KEY,attempt_id TEXT NOT NULL,receipt_hash TEXT NOT NULL,reconciled_at TEXT NOT NULL);`)
		if e != nil {
			return e
		}
		rows, e := c.QueryContext(ctx, "PRAGMA table_info(budget_attempts)")
		if e != nil {
			return e
		}
		has := false
		for rows.Next() {
			var cid, nn, pk int
			var name, typ string
			var def any
			if e = rows.Scan(&cid, &name, &typ, &nn, &def, &pk); e != nil {
				rows.Close()
				return e
			}
			if name == "unbounded_exposure" {
				has = true
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		if !has {
			if _, e = c.ExecContext(ctx, "ALTER TABLE budget_attempts ADD COLUMN unbounded_exposure INTEGER NOT NULL DEFAULT 0"); e != nil {
				return e
			}
		}
		_, e = c.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS budget_current_known(
  window_start TEXT NOT NULL,lane TEXT NOT NULL,amount INTEGER NOT NULL,PRIMARY KEY(window_start,lane));
DELETE FROM budget_current_known;
CREATE TRIGGER IF NOT EXISTS budget_current_insert AFTER INSERT ON budget_attempts WHEN NEW.known_nano IS NOT 0 BEGIN
 DELETE FROM budget_current_known WHERE window_start=NEW.window_start;
END;
CREATE TRIGGER IF NOT EXISTS budget_current_delete AFTER DELETE ON budget_attempts WHEN OLD.known_nano IS NOT 0 BEGIN
 DELETE FROM budget_current_known WHERE window_start=OLD.window_start;
END;
CREATE TRIGGER IF NOT EXISTS budget_current_update AFTER UPDATE OF known_nano,lane,window_start ON budget_attempts BEGIN
 DELETE FROM budget_current_known WHERE window_start IN (NEW.window_start,OLD.window_start)
   AND (OLD.window_start<>NEW.window_start OR OLD.lane<>NEW.lane
       OR typeof(NEW.known_nano)<>'integer' OR NEW.known_nano<0
       OR typeof(OLD.known_nano)<>'integer' OR OLD.known_nano<0);
 UPDATE budget_current_known SET amount=amount-OLD.known_nano+NEW.known_nano
   WHERE window_start=NEW.window_start AND lane=NEW.lane;
END;
CREATE INDEX IF NOT EXISTS budget_open_state_idx ON budget_attempts(state) WHERE state IN ('reserved','started','partial','unknown');
CREATE INDEX IF NOT EXISTS budget_held_nonzero_idx ON budget_attempts(id) WHERE held_nano IS NOT 0;CREATE INDEX IF NOT EXISTS budget_overrun_idx ON budget_attempts(id) WHERE overrun IS NOT 0;CREATE INDEX IF NOT EXISTS budget_unbounded_idx ON budget_attempts(id) WHERE unbounded_exposure IS NOT 0;CREATE INDEX IF NOT EXISTS budget_request_attempt_idx ON budget_attempts(json_extract(payload,'$.requestId'),json_extract(payload,'$.attempt'));`)
		return e
	})
	return l, err
}

type BudgetAttemptView struct {
	Currency                                   string
	Request                                    Reservation
	Policy                                     BudgetPolicy
	BootID, State, WindowStart, CreatedAt      string
	StartedAt, SettledAt, Usage, ReceiptHash   sql.NullString
	ReservedNanoUSD, KnownNanoUSD, HeldNanoUSD int64
	Overrun, UnboundedExposure                 bool
}
type budgetRow struct {
	BudgetAttemptView
	payload, hash string
}

const budgetColumns = "payload,payload_hash,policy,boot_id,state,window_start,reserved_nano,known_nano,held_nano,created_at,started_at,settled_at,usage,receipt_hash,overrun,unbounded_exposure"

func readBudgetRow(scan interface{ Scan(...any) error }) (r budgetRow, err error) {
	var policy string
	r.Currency = "USD"
	err = scan.Scan(&r.payload, &r.hash, &policy, &r.BootID, &r.State, &r.WindowStart, &r.ReservedNanoUSD, &r.KnownNanoUSD, &r.HeldNanoUSD, &r.CreatedAt, &r.StartedAt, &r.SettledAt, &r.Usage, &r.ReceiptHash, &r.Overrun, &r.UnboundedExposure)
	if err != nil {
		return
	}
	if err = json.Unmarshal([]byte(r.payload), &r.Request); err != nil {
		return
	}
	err = json.Unmarshal([]byte(policy), &r.Policy)
	return
}
func ledgerRow(ctx context.Context, c *sql.Conn, id string) (budgetRow, error) {
	r, e := readBudgetRow(c.QueryRowContext(ctx, "SELECT "+budgetColumns+" FROM budget_attempts WHERE id=?", id))
	if errors.Is(e, sql.ErrNoRows) {
		e = errors.New("budget_attempt_missing")
	}
	return r, e
}
func ledgerRows(ctx context.Context, c *sql.Conn, where string, args ...any) ([]budgetRow, error) {
	rows, e := c.QueryContext(ctx, "SELECT "+budgetColumns+" FROM budget_attempts "+where, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []budgetRow{}
	for rows.Next() {
		r, e := readBudgetRow(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (l *SQLLedger) Get(ctx context.Context, id string) (v BudgetAttemptView, err error) {
	err = l.transaction(ctx, func(c *sql.Conn) error { r, e := ledgerRow(ctx, c, id); v = r.BudgetAttemptView; return e })
	return
}

type BudgetCoverage struct {
	Currency, WindowStart                                                                                                                                   string
	ExternalKnownNanoUSD, ExternalUnknownReceipts, KnownNanoUSD, HeldNanoUSD, CarriedNanoUSD, UnresolvedNanoUSD, AdmissionExposureNanoUSD, RemainingNanoUSD int64
	LaneExposureNanoUSD                                                                                                                                     map[string]int64
	OverrunAttempts, UnboundedAttempts                                                                                                                      int64
	externalKnownAllTime, externalKnownReceipts                                                                                                             int64
}

// The projection is local to the active budget window. Installation drops
// any old projection, not the ledger. A writer lazily primes a previously
// unseen day under BEGIN IMMEDIATE; read-only publishers never create it.
// Settlement and reconciliation apply the delta in the same transaction as
// the receipt. A legacy insert, deletion, lane transfer or rollover cannot
// leave a partial projection: an untracked day uses the reference query.
const knownByLane = `SELECT lane,
  CASE WHEN min(typeof(known_nano)='integer' AND known_nano>=0) THEN sum(known_nano) ELSE -1 END AS amount
  FROM budget_attempts INDEXED BY budget_window_idx WHERE window_start=?1 GROUP BY lane`

func (v *BudgetCoverage) addAttempts(ctx context.Context, c *sql.Conn, prime bool) error {
	var prepared bool
	if err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM budget_current_known WHERE window_start=?)`, v.WindowStart).Scan(&prepared); err != nil {
		return err
	}
	if !prepared && prime {
		if _, err := c.ExecContext(ctx, "DELETE FROM budget_current_known"); err != nil {
			return err
		}
		// A settlement can be the first charge in any of the three lanes.
		if _, err := c.ExecContext(ctx, `INSERT INTO budget_current_known(window_start,lane,amount)
            SELECT ?1,lane,amount FROM (`+knownByLane+`)`, v.WindowStart); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `INSERT OR IGNORE INTO budget_current_known VALUES
            (?1,'foreground',0),(?1,'realtime',0),(?1,'maintenance',0)`, v.WindowStart); err != nil {
			return err
		}
		prepared = true
	}
	known := knownByLane
	if prepared {
		known = `SELECT lane, CASE WHEN typeof(amount)='integer' THEN amount ELSE -1 END AS amount FROM budget_current_known WHERE window_start=?1`
	}
	// Today's known amounts and global sparse holds have disjoint measures,
	// even for an unresolved or overrun attempt with both components.
	exposure := `SELECT lane,1,0,amount,0 FROM (` + known + `)
UNION ALL
SELECT lane,window_start=?1,state IN ('partial','unknown'),0,
       CASE WHEN min(typeof(held_nano)='integer' AND held_nano>=0) THEN sum(held_nano) ELSE -1 END
FROM budget_attempts INDEXED BY budget_held_nonzero_idx
WHERE held_nano IS NOT 0 GROUP BY 1,2,3`
	rows, err := c.QueryContext(ctx, exposure, v.WindowStart)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var lane string
		var current, unresolved bool
		var known, held int64
		if err = rows.Scan(&lane, &current, &unresolved, &known, &held); err != nil {
			return err
		}
		v.KnownNanoUSD, err = budgetSum(v.KnownNanoUSD, known)
		if err != nil {
			return err
		}
		target := &v.CarriedNanoUSD
		if current {
			target = &v.HeldNanoUSD
		}
		*target, err = budgetSum(*target, held)
		if err != nil {
			return err
		}
		if unresolved {
			v.UnresolvedNanoUSD, err = budgetSum(v.UnresolvedNanoUSD, held)
			if err != nil {
				return err
			}
		}
		v.LaneExposureNanoUSD[lane], err = budgetSum(v.LaneExposureNanoUSD[lane], held, known)
		if err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		if err.Error() == "integer overflow" {
			return errors.New("budget_amount_overflow")
		}
		return err
	}
	return c.QueryRowContext(ctx, `SELECT
        (SELECT count(*) FROM budget_attempts INDEXED BY budget_overrun_idx WHERE overrun IS NOT 0),
        (SELECT count(*) FROM budget_attempts INDEXED BY budget_unbounded_idx WHERE unbounded_exposure IS NOT 0)`).Scan(&v.OverrunAttempts, &v.UnboundedAttempts)
}

func (l *SQLLedger) coverage(ctx context.Context, c *sql.Conn, p BudgetPolicy) (BudgetCoverage, error) {
	return l.windowCoverage(ctx, c, p, l.at()[:10], false)
}

func (l *SQLLedger) windowCoverage(ctx context.Context, c *sql.Conn, p BudgetPolicy, day string, prime bool) (v BudgetCoverage, err error) {
	if err = validBudgetPolicy(p); err != nil {
		return
	}
	v.Currency = "USD"
	v.WindowStart = day
	v.LaneExposureNanoUSD = map[string]int64{"foreground": 0, "realtime": 0, "maintenance": 0}
	receipts, err := (externalcost.Storage{DB: c}).Current(ctx)
	if err != nil {
		return
	}
	for _, receipt := range receipts {
		date, amount, known := receipt.Spend()
		if !known {
			v.ExternalUnknownReceipts++
			continue
		}
		v.externalKnownReceipts++
		v.externalKnownAllTime, err = budgetSum(v.externalKnownAllTime, amount)
		if err != nil {
			return
		}
		if date == v.WindowStart {
			v.ExternalKnownNanoUSD, err = budgetSum(v.ExternalKnownNanoUSD, amount)
			if err != nil {
				return
			}
		}
	}
	v.KnownNanoUSD = v.ExternalKnownNanoUSD
	if err = v.addAttempts(ctx, c, prime); err != nil {
		return
	}
	v.AdmissionExposureNanoUSD, err = budgetSum(v.KnownNanoUSD, v.HeldNanoUSD, v.CarriedNanoUSD)
	if err != nil {
		return
	}
	if v.ExternalUnknownReceipts == 0 && (p.Mode == "best_effort" || v.UnboundedAttempts == 0) {
		v.RemainingNanoUSD = max(int64(0), p.DailyNanoUSD-v.AdmissionExposureNanoUSD)
	}
	return
}
func (l *SQLLedger) Coverage(ctx context.Context, p BudgetPolicy) (v BudgetCoverage, e error) {
	e = l.transaction(ctx, func(c *sql.Conn) error { var err error; v, err = l.coverage(ctx, c, p); return err })
	return
}
func (l *SQLLedger) Reserve(ctx context.Context, r Reservation, p BudgetPolicy) error {
	payload, e := canonicalBudget(r)
	if e != nil {
		return e
	}
	amount, e := QuoteEstimate(r.Estimate, r.Prices, p.Mode)
	if e != nil {
		return e
	}
	if e = validBudgetPolicy(p); e != nil {
		return e
	}
	return l.transaction(ctx, func(c *sql.Conn) error {
		var hash string
		e := c.QueryRowContext(ctx, "SELECT payload_hash FROM budget_attempts WHERE id=?", r.ID).Scan(&hash)
		if e == nil {
			if hash != budgetHash(payload) {
				return errors.New("budget_idempotency_conflict")
			}
			return nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		var duplicate string
		e = c.QueryRowContext(ctx, "SELECT id FROM budget_attempts WHERE json_extract(payload,'$.requestId')=? AND json_extract(payload,'$.attempt')=?", r.RequestID, r.Attempt).Scan(&duplicate)
		if e == nil {
			return errors.New("budget_attempt_identity_conflict")
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		at := l.at()
		coverage, e := l.windowCoverage(ctx, c, p, at[:10], true)
		if e != nil {
			return e
		}
		if coverage.ExternalUnknownReceipts > 0 {
			return errors.New("budget_external_cost_unknown")
		}
		if p.Mode != "best_effort" && coverage.UnboundedAttempts > 0 {
			return errors.New("budget_unbounded_exposure")
		}
		overruns, e := ledgerRows(ctx, c, "WHERE overrun IS NOT 0")
		if e != nil {
			return e
		}
		for _, old := range overruns {
			prior := old.Request
			if prior.ProviderID == r.ProviderID && prior.ModelID == r.ModelID && prior.Estimate.ContractVersion == r.Estimate.ContractVersion && prior.Estimate.EstimatorVersion == r.Estimate.EstimatorVersion {
				return errors.New("budget_contract_overrun")
			}
		}
		if coverage.UnresolvedNanoUSD > p.MaxUnresolvedNanoUSD {
			return errors.New("budget_unresolved_limit")
		}
		if amount > coverage.RemainingNanoUSD {
			return errors.New("budget_daily_limit")
		}
		if cap, ok := p.LaneDailyNanoUSD[r.Lane]; ok {
			sum, e := budgetSum(coverage.LaneExposureNanoUSD[r.Lane], amount)
			if e != nil {
				return e
			}
			if sum > cap {
				return errors.New("budget_lane_limit")
			}
		}
		if r.TurnID != "" {
			prior, e := ledgerRows(ctx, c, "WHERE turn_id=? AND state!='released'", r.TurnID)
			if e != nil {
				return e
			}
			if p.PerTurnCalls != nil && int64(len(prior)) >= *p.PerTurnCalls {
				return errors.New("budget_turn_calls")
			}
			amounts := []int64{amount}
			tokens := []int64{r.Estimate.InputUpperTokens, r.Estimate.OutputUpperTokens}
			for _, row := range prior {
				amounts = append(amounts, row.KnownNanoUSD, row.HeldNanoUSD)
				tokens = append(tokens, row.Request.Estimate.InputUpperTokens, row.Request.Estimate.OutputUpperTokens)
			}
			if p.PerTurnNanoUSD != nil {
				sum, e := budgetSum(amounts...)
				if e != nil {
					return e
				}
				if sum > *p.PerTurnNanoUSD {
					return errors.New("budget_turn_amount")
				}
			}
			sum, e := budgetSum(tokens...)
			if e != nil {
				return e
			}
			if p.PerTurnTokens != nil && sum > *p.PerTurnTokens {
				return errors.New("budget_turn_tokens")
			}
		} else if p.PerTurnNanoUSD != nil || p.PerTurnTokens != nil || p.PerTurnCalls != nil {
			return errors.New("budget_turn_identity_required")
		}
		var turn any
		if r.TurnID != "" {
			turn = r.TurnID
		}
		_, e = c.ExecContext(ctx, "INSERT INTO budget_attempts(id,payload_hash,payload,policy,boot_id,state,window_start,lane,turn_id,reserved_nano,known_nano,held_nano,created_at) VALUES(?,?,?,?,?,'reserved',?,?,?,?,0,?,?)", r.ID, budgetHash(payload), payload, policyJSON(p), l.BootID, at[:10], r.Lane, turn, amount, amount, at)
		return e
	})
}
func (l *SQLLedger) Start(ctx context.Context, id string) (started bool, e error) {
	e = l.transaction(ctx, func(c *sql.Conn) error {
		r, e := ledgerRow(ctx, c, id)
		if e != nil {
			return e
		}
		if r.BootID != l.BootID {
			return errors.New("budget_attempt_owner")
		}
		if r.State != "reserved" {
			return nil
		}
		v, e := l.windowCoverage(ctx, c, r.Policy, l.at()[:10], true)
		if e != nil {
			return e
		}
		if v.ExternalUnknownReceipts > 0 {
			return errors.New("budget_external_cost_unknown")
		}
		if v.AdmissionExposureNanoUSD > r.Policy.DailyNanoUSD {
			return errors.New("budget_daily_limit")
		}
		_, e = c.ExecContext(ctx, "UPDATE budget_attempts SET state='started',started_at=? WHERE id=?", l.at(), id)
		started = e == nil
		return e
	})
	if e != nil {
		started = false
	}
	return
}
func (l *SQLLedger) Release(ctx context.Context, id string) error {
	return l.transaction(ctx, func(c *sql.Conn) error {
		r, e := ledgerRow(ctx, c, id)
		if e != nil {
			return e
		}
		if r.State == "released" {
			return nil
		}
		if r.BootID != l.BootID || r.State != "reserved" {
			return errors.New("budget_release_started")
		}
		_, e = c.ExecContext(ctx, "UPDATE budget_attempts SET state='released',held_nano=0,settled_at=? WHERE id=?", l.at(), id)
		return e
	})
}

// releaseUnsent clears only an owned start that the native transport proved
// never escaped to HTTP. Preserve the actual local start and audit timestamps.
func (l *SQLLedger) releaseUnsent(ctx context.Context, id string) error {
	return l.transaction(ctx, func(c *sql.Conn) error {
		result, err := c.ExecContext(ctx, `UPDATE budget_attempts SET state='released',held_nano=0,settled_at=?
			WHERE id=? AND boot_id=? AND state='started' AND known_nano=0`, l.at(), id, l.BootID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err == nil && n != 1 {
			return errors.New("budget_invalid_transition")
		}
		return err
	})
}
func (l *SQLLedger) Unknown(ctx context.Context, id string) error {
	return l.transaction(ctx, func(c *sql.Conn) error {
		r, e := ledgerRow(ctx, c, id)
		if e != nil {
			return e
		}
		if r.State == "unknown" {
			return nil
		}
		if r.State != "started" {
			return errors.New("budget_invalid_transition")
		}
		_, e = c.ExecContext(ctx, "UPDATE budget_attempts SET state='unknown',settled_at=? WHERE id=?", l.at(), id)
		return e
	})
}
func (l *SQLLedger) settle(ctx context.Context, c *sql.Conn, id string, u map[string]any, snapshot string) error {
	r, e := ledgerRow(ctx, c, id)
	if e != nil {
		return e
	}
	hash := budgetHash(snapshot)
	if r.ReceiptHash.Valid && r.ReceiptHash.String != "" {
		if r.ReceiptHash.String != hash {
			return errors.New("budget_receipt_conflict")
		}
		return nil
	}
	if r.State != "started" && r.State != "unknown" {
		return errors.New("budget_invalid_transition")
	}
	known, complete, useful, e := budgetActual(u, r.Request.Prices)
	if e != nil {
		return e
	}
	ordinary, partition := budgetPartition(u)
	if !partition {
		ordinary = usageN(u, "ordinaryInputTokens")
	}
	ttl := int64(0)
	for _, k := range budgetTokenKeys[5:] {
		ttl += usageN(u, k)
	}
	allowed := map[string]bool{}
	for _, k := range r.Request.Estimate.InputCategories {
		allowed[k] = true
	}
	violation := false
	if validBudgetUsage(u) {
		violation = ordinary > 0 && !allowed["inputUsdPerMillion"] || usageN(u, "cacheReadInputTokens") > 0 && !allowed["cacheReadUsdPerMillion"] || usageN(u, "cacheWriteInputTokens")-ttl > 0 && !allowed["cacheWriteUsdPerMillion"]
		for i, k := range budgetTokenKeys[5:] {
			violation = violation || usageN(u, k) > 0 && !allowed[budgetPriceKeys[4+i]]
		}
	}
	overrun := violation || known > r.ReservedNanoUSD || usageN(u, "inputTokens") > r.Request.Estimate.InputUpperTokens || usageN(u, "outputTokens") > r.Request.Estimate.OutputUpperTokens
	state := "unknown"
	held := max(int64(0), r.ReservedNanoUSD-known)
	if useful {
		state = "partial"
	}
	if complete {
		state = "complete"
		held = 0
	}
	_, e = c.ExecContext(ctx, "UPDATE budget_attempts SET state=?,known_nano=?,held_nano=?,usage=?,receipt_hash=?,settled_at=?,overrun=?,unbounded_exposure=? WHERE id=?", state, known, held, snapshot, hash, l.at(), overrun, overrun && !complete, id)
	return e
}
func (l *SQLLedger) Settle(ctx context.Context, id string, input map[string]any) error {
	u, s := budgetUsage(input)
	return l.transaction(ctx, func(c *sql.Conn) error { return l.settle(ctx, c, id, u, s) })
}

// Reconcile requires independently verified receipt evidence. It never accepts
// an estimate as proof and atomically records the evidence identity with settlement.
func (l *SQLLedger) Reconcile(ctx context.Context, id string, input map[string]any, evidenceID string) error {
	if e := validBudgetID(evidenceID); e != nil {
		return e
	}
	u, s := budgetUsage(input)
	return l.transaction(ctx, func(c *sql.Conn) error {
		var priorID, hash string
		e := c.QueryRowContext(ctx, "SELECT attempt_id,receipt_hash FROM budget_reconciliations WHERE evidence_id=?", evidenceID).Scan(&priorID, &hash)
		if e == nil {
			if priorID != id || hash != budgetHash(s) {
				return errors.New("budget_reconciliation_conflict")
			}
			_, e = ledgerRow(ctx, c, id)
			return e
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		r, e := ledgerRow(ctx, c, id)
		if e != nil {
			return e
		}
		if r.State != "unknown" && r.State != "partial" {
			return errors.New("budget_invalid_transition")
		}
		_, complete, _, e := budgetActual(u, r.Request.Prices)
		if e != nil {
			return e
		}
		if !complete {
			return errors.New("budget_reconciliation_incomplete")
		}
		if _, e = c.ExecContext(ctx, "UPDATE budget_attempts SET state='unknown',receipt_hash=NULL WHERE id=?", id); e != nil {
			return e
		}
		if e = l.settle(ctx, c, id, u, s); e != nil {
			return e
		}
		_, e = c.ExecContext(ctx, "INSERT INTO budget_reconciliations VALUES(?,?,?,?)", evidenceID, id, budgetHash(s), l.at())
		return e
	})
}

// RecoverDeadBoot is deliberately explicit: elapsed time is not proof of death.
func (l *SQLLedger) RecoverDeadBoot(ctx context.Context, confirmedDeadBootID string) (count int64, e error) {
	if e = validBudgetID(confirmedDeadBootID); e != nil {
		return
	}
	if confirmedDeadBootID == l.BootID {
		return 0, errors.New("budget_active_boot")
	}
	e = l.transaction(ctx, func(c *sql.Conn) error {
		r, e := c.ExecContext(ctx, "UPDATE budget_attempts SET state='released',held_nano=0,settled_at=? WHERE boot_id=? AND state='reserved'", l.at(), confirmedDeadBootID)
		if e != nil {
			return e
		}
		count, e = r.RowsAffected()
		if e != nil {
			return e
		}
		r, e = c.ExecContext(ctx, "UPDATE budget_attempts SET state='unknown',settled_at=? WHERE boot_id=? AND state='started'", l.at(), confirmedDeadBootID)
		if e != nil {
			return e
		}
		n, e := r.RowsAffected()
		count += n
		return e
	})
	if e != nil {
		count = 0
	}
	return
}

// MarshalJSON retains the source's public view, while SQL nulls and canonical
// persisted usage remain available to native callers without re-encoding them.
func (v BudgetAttemptView) MarshalJSON() ([]byte, error) {
	payload, e := canonicalBudget(v.Request)
	if e != nil {
		return nil, e
	}
	out := map[string]any{"request": json.RawMessage(payload), "bootId": v.BootID, "currency": "USD", "policy": json.RawMessage(policyJSON(v.Policy)), "state": v.State, "windowStart": v.WindowStart, "createdAt": v.CreatedAt, "reservedNanoUsd": v.ReservedNanoUSD, "knownNanoUsd": v.KnownNanoUSD, "heldNanoUsd": v.HeldNanoUSD, "overrun": v.Overrun, "unboundedExposure": v.UnboundedExposure}
	if v.StartedAt.Valid && v.StartedAt.String != "" {
		out["startedAt"] = v.StartedAt.String
	}
	if v.SettledAt.Valid && v.SettledAt.String != "" {
		out["settledAt"] = v.SettledAt.String
	}
	if v.Usage.Valid && v.Usage.String != "" {
		out["usage"] = json.RawMessage(v.Usage.String)
	}
	return json.Marshal(out)
}
func (v BudgetCoverage) MarshalJSON() ([]byte, error) { return json.Marshal(v.wire()) }

func (v BudgetCoverage) wire() map[string]any {
	return map[string]any{"currency": v.Currency, "windowStart": v.WindowStart, "externalKnownNanoUsd": v.ExternalKnownNanoUSD, "externalUnknownReceipts": v.ExternalUnknownReceipts, "knownNanoUsd": v.KnownNanoUSD, "heldNanoUsd": v.HeldNanoUSD, "carriedNanoUsd": v.CarriedNanoUSD, "unresolvedNanoUsd": v.UnresolvedNanoUSD, "admissionExposureNanoUsd": v.AdmissionExposureNanoUSD, "remainingNanoUsd": v.RemainingNanoUSD, "laneExposureNanoUsd": v.LaneExposureNanoUSD, "overrunAttempts": v.OverrunAttempts, "unboundedAttempts": v.UnboundedAttempts}
}
