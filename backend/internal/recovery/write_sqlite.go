package recovery

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/mattn/go-sqlite3"
)

// ErrCommitOutcomeUnknown means COMMIT returned an error after SQLite left its
// transaction (or its native state could not be read). The caller must inspect
// durable state; blindly retrying/replaying the mutation is not safe.
var ErrCommitOutcomeUnknown = errors.New("recovery_commit_outcome_unknown")

type CommitError struct {
	Database string
	Cause    error
}

func (e *CommitError) Error() string {
	return fmt.Sprintf("%s: %s: %v", ErrCommitOutcomeUnknown, e.Database, e.Cause)
}
func (e *CommitError) Unwrap() []error { return []error{ErrCommitOutcomeUnknown, e.Cause} }

type commitExec func(context.Context, *sql.Conn, string) error

func execCommit(ctx context.Context, conn *sql.Conn, database string) (err error) {
	// An independent sidecar reader permits BEGIN IMMEDIATE but can still
	// block the DELETE-journal COMMIT. Native busy sleeps skip interrupts;
	// never give them more than the caller's remaining deadline. No replay:
	// commitOwned still classifies the actual native transaction outcome.
	if deadline, ok := ctx.Deadline(); ok && database == "authority" {
		bg := context.Background()
		var timeout int64
		if err = conn.QueryRowContext(bg, "PRAGMA busy_timeout").Scan(&timeout); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.DeadlineExceeded
		}
		if ms := remaining.Milliseconds(); ms < timeout {
			if _, err = conn.ExecContext(bg, fmt.Sprintf("PRAGMA busy_timeout=%d", ms)); err != nil {
				return err
			}
			defer restoreBusyTimeout(conn, timeout, &err)
		}
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

func restoreBusyTimeout(conn *sql.Conn, timeout int64, result *error) {
	if _, restore := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout=%d", timeout)); restore != nil {
		*result = errors.Join(*result, restore, rollbackOwned(conn))
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}
func commitOwned(ctx context.Context, conn *sql.Conn, database string, exec commitExec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if exec == nil {
		exec = execCommit
	}
	if err := exec(ctx, conn, database); err != nil {
		active, stateErr := transactionActive(conn)
		if stateErr != nil || !active {
			return &CommitError{database, errors.Join(err, stateErr)}
		}
		return err
	}
	return nil
}

// Even BEGIN can finish in SQLite just as the driver returns cancellation.
// Clean up its native outcome before returning a failed acquisition.
func beginOwned(ctx context.Context, conn *sql.Conn, statement string) error {
	active, err := transactionActive(conn)
	if err != nil {
		return err
	}
	if active {
		return errors.New("recovery_transaction_active")
	}
	if statement == "BEGIN IMMEDIATE" && ctx.Done() != nil {
		err = beginCancellable(ctx, conn)
	} else {
		_, err = conn.ExecContext(ctx, statement)
	}
	if err != nil {
		return errors.Join(err, rollbackOwned(conn))
	}
	return nil
}

// sqlite3_interrupt does not wake the native busy sleep. Move only the
// pre-transaction wait into Go. Preserve the connection's configured budget,
// restoring the native policy before any other statement (especially COMMIT).
func beginCancellable(ctx context.Context, conn *sql.Conn) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	var timeout int64
	bg := context.Background()
	if err = conn.QueryRowContext(bg, "PRAGMA busy_timeout").Scan(&timeout); err != nil {
		return err
	}
	if timeout == 0 {
		_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		return err
	}
	if _, err = conn.ExecContext(bg, "PRAGMA busy_timeout=0"); err != nil {
		return err
	}
	defer restoreBusyTimeout(conn, timeout, &err)
	// Match the backoff used by SQLite's sqliteDefaultBusyCallback.
	delays := [...]int{1, 2, 5, 10, 15, 20, 25, 25, 25, 50, 50, 100}
	until := time.Now().Add(time.Duration(timeout) * time.Millisecond)
	for i := 0; ; i++ {
		_, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			return ctx.Err()
		}
		sqlite, ok := err.(sqlite3.Error)
		left := time.Until(until)
		if !ok || sqlite.Code != sqlite3.ErrBusy || left <= 0 {
			return err
		}
		// Never retry after acquisition, transaction loss, or an unknown
		// outcome. No application SQL or callback has run at this point.
		if active, check := transactionActive(conn); check != nil || active {
			return errors.Join(err, check)
		}
		delay := time.Duration(delays[min(i, len(delays)-1)]) * time.Millisecond
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(left, delay)):
		}
	}
}

func transactionActive(conn *sql.Conn) (active bool, err error) {
	err = conn.Raw(func(raw any) error {
		native, ok := raw.(*sqlite3.SQLiteConn)
		if !ok {
			return errors.New("recovery_sqlite_driver_required")
		}
		active = !native.AutoCommit()
		return nil
	})
	return
}

// SQLite can automatically roll back on interrupts, I/O errors or trigger
// RAISE(ROLLBACK). Consult sqlite3_get_autocommit, not a Go ownership counter.
// A connection whose rollback cannot be verified is discarded, never pooled.
func rollbackOwned(conn *sql.Conn) error {
	active, err := transactionActive(conn)
	if err == nil && !active {
		return nil
	}
	if err == nil {
		_, err = conn.ExecContext(context.Background(), "ROLLBACK")
		stillActive, stateErr := transactionActive(conn)
		if stateErr == nil && !stillActive {
			return err
		}
		err = errors.Join(err, stateErr, errors.New("recovery_transaction_cleanup_failed"))
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	return err
}

// SQLITE_RECURSIVE is a stable SQLite authorizer opcode, not exported by go-sqlite3.
const sqliteRecursive = 33

func protectMutation(conn *sql.Conn, enabled bool) error {
	return protectMain(conn, enabled, true, false)
}
func protectPreparation(conn *sql.Conn) error { return protectMain(conn, true, false, false) }
func protectMain(conn *sql.Conn, enabled, writable, holdSchemaRead bool) error {
	return conn.Raw(func(raw any) error {
		native, ok := raw.(*sqlite3.SQLiteConn)
		if !ok {
			return errors.New("recovery_sqlite_driver_required")
		}
		if !enabled {
			native.RegisterAuthorizer(nil)
			return nil
		}
		native.RegisterAuthorizer(func(op int, table, argument string, database string) int {
			if mainDataVersionRead(op, table, argument, database) {
				return sqlite3.SQLITE_OK
			}
			switch op {
			case sqlite3.SQLITE_SELECT, sqlite3.SQLITE_FUNCTION, sqliteRecursive:
				return sqlite3.SQLITE_OK
			case sqlite3.SQLITE_READ:
				if database == "main" {
					return sqlite3.SQLITE_OK
				}
			case sqlite3.SQLITE_PRAGMA:
				if holdSchemaRead && table == "table_xinfo" && argument == "recovery_model_hold" && database == "main" {
					return sqlite3.SQLITE_OK
				}
			case sqlite3.SQLITE_INSERT, sqlite3.SQLITE_UPDATE, sqlite3.SQLITE_DELETE:
				if writable && database == "main" && table != "recovery_gate" && table != "sqlite_master" && table != "sqlite_schema" {
					return sqlite3.SQLITE_OK
				}
			}
			// No caller COMMIT/ROLLBACK, SAVEPOINT, ATTACH, other PRAGMA, schema mutation,
			// or gate forgery. This also applies to statements executed by triggers.
			return sqlite3.SQLITE_DENY
		})
		return nil
	})
}
