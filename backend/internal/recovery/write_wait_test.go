package recovery

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

func TestReservationCancellationReleasesMainWhileSidecarStillHeld(t *testing.T) {
	f := newWriterFixture(t)
	if _, err := f.external.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		returned <- f.authority.WithWriteSession(ctx, f.main, func(tx *WriteSession) error {
			_, e := tx.AppendIntent(Source{"scene", "held"})
			return e
		})
	}()
	select {
	case e := <-returned:
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatal(e)
		}
	case <-time.After(2 * time.Second):
		_, _ = f.external.Exec("ROLLBACK")
		<-returned
		t.Fatal("canceled request still waiting for native sidecar lock")
	}
	if f.main.Stats().InUse != 0 {
		t.Fatal("main pool slot retained")
	}
	var timeout int
	if e := f.authority.conn.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&timeout); e != nil || timeout != 5000 {
		t.Fatal(timeout, e)
	}
	if _, e := f.external.Exec("ROLLBACK"); e != nil {
		t.Fatal(e)
	}
	if head, e := f.authority.Head(t.Context()); e != nil || head != f.gate.Head {
		t.Fatal(head, e)
	}
	if _, e := f.authority.Write(t.Context(), f.main, []Revocation{Source{"scene", "later"}}, 1, noMutation); e != nil {
		t.Fatal(e)
	}
}

func TestReservationPreservesNativeBudgetAndDoesNotReplayWork(t *testing.T) {
	f := newWriterFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, e := f.authority.conn.ExecContext(ctx, "PRAGMA busy_timeout=50"); e != nil {
		t.Fatal(e)
	}
	if _, e := f.external.Exec("BEGIN IMMEDIATE"); e != nil {
		t.Fatal(e)
	}
	called := false
	err := f.authority.Publish(ctx, f.main, func(*sql.Conn) ([]byte, error) { called = true; return nil, nil }, func([]byte) error { called = true; return nil })
	var code sqlite3.Error
	if called || !errors.As(err, &code) || code.Code != sqlite3.ErrBusy {
		t.Fatal(called, err)
	}
	var ms int
	if e := f.authority.conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&ms); e != nil || ms != 50 {
		t.Fatal(ms, e)
	}
	if _, e := f.external.Exec("ROLLBACK"); e != nil {
		t.Fatal(e)
	}
	if _, e := f.authority.conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); e != nil {
		t.Fatal(e)
	}
	if _, e := f.external.Exec("BEGIN; SELECT id FROM identity"); e != nil {
		t.Fatal(e)
	}
	if _, e := f.authority.Append(ctx, Source{"scene", "busy"}, f.gate.Head, false); !errors.As(e, &code) || code.Code != sqlite3.ErrBusy || errors.Is(e, ErrCommitOutcomeUnknown) {
		t.Fatal("unexpected commit result", e)
	}
	if _, e := f.external.Exec("ROLLBACK"); e != nil {
		t.Fatal(e)
	}
	if head, e := f.authority.Head(ctx); e != nil || head != f.gate.Head {
		t.Fatal(head, e)
	}
}

func TestReadPublisherCanceledWaiterDoesNotCheckOutMain(t *testing.T) {
	f := newWriterFixture(t)
	tracker := new(publisherInitTracker)
	r, err := NewReadPublisherWithInitializer(t.Context(), f.main, f.authority, tracker.initializer(false))
	if err != nil {
		t.Fatal(err)
	}
	defer r.CloseAndWait(context.Background())
	r.main.SetMaxIdleConns(0)
	before := tracker.made.Load()
	r.authority.mu.Lock()
	defer r.authority.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = r.Publish(ctx, func(*sql.Conn) ([]byte, error) { t.Fatal("unexpected projection"); return nil, nil }, func([]byte) error { t.Fatal("unexpected emit"); return nil })
	if !errors.Is(err, context.DeadlineExceeded) || tracker.made.Load() != before {
		t.Fatalf("waiter opened extra connections: %d -> %d, %v", before, tracker.made.Load(), err)
	}
}

func TestSidecarCommitWaitCannotOutliveShortBudgetAndLeaveUnacknowledgedIntent(t *testing.T) {
	f := newWriterFixture(t)
	// A shared reader only conflicts at COMMIT, not the initial reservation.
	if _, e := f.external.Exec("BEGIN; SELECT id FROM identity"); e != nil {
		t.Fatal(e)
	}
	released := make(chan error, 1)
	release := func() { _, e := f.external.Exec("ROLLBACK"); released <- e }
	timer := time.AfterFunc(time.Second, release)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := f.authority.WithWriteSession(ctx, f.main, func(tx *WriteSession) error {
		_, e := tx.AppendIntent(Source{"scene", "held-at-commit"})
		return e
	})
	if timer.Stop() {
		release()
	}
	if e := <-released; e != nil {
		t.Fatal(e)
	}
	var code sqlite3.Error
	if errors.Is(err, ErrCommitOutcomeUnknown) || (!errors.Is(err, context.DeadlineExceeded) && (!errors.As(err, &code) || code.Code != sqlite3.ErrBusy)) {
		t.Fatal("unexpected commit outcome", err)
	}
	if head, e := f.authority.Head(t.Context()); e != nil || head != f.gate.Head {
		t.Fatal("late intent with no main ACK", head, e)
	}
	assertMain(t, f, "original", 0, 1)
	var ms int
	if e := f.authority.conn.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&ms); e != nil || ms != 5000 {
		t.Fatal(ms, e)
	}
	if _, e := f.authority.Write(t.Context(), f.main, []Revocation{Source{"scene", "next"}}, 1, noMutation); e != nil {
		t.Fatal(e)
	}
}
