package recovery

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func preparedFixture(t *testing.T) (writerFixture, *ReadPublisher) {
	t.Helper()
	f := newWriterFixture(t)
	r, err := NewReadPublisher(t.Context(), f.main, f.authority)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.CloseAndWait(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return f, r
}

// Deliberately leave an unconsumed row in the native cursor. Recovery
// must close it before checking whether a newer main snapshot exists.
func readPreparedValue(s *WorkingSetReadSession, value *string) error {
	rows, e := s.Query("SELECT value FROM main.data UNION ALL SELECT value FROM main.data")
	if e != nil {
		return e
	}
	if !rows.Next() {
		return errors.Join(sql.ErrNoRows, rows.Err())
	}
	return rows.Scan(value)
}

func TestPreparedReleasesAuthorityAndRevalidatesMain(t *testing.T) {
	f, r := preparedFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := f.external.Exec("PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	var reads, emits int
	err := r.PublishPrepared(ctx, func(c *WorkingSetReadSession) ([]byte, error) {
		reads++
		var value string
		if err := readPreparedValue(c, &value); err != nil {
			return nil, err
		}
		if reads == 1 {
			// Neither the private mutex nor the native reservation may remain
			// held by a slow projection. The original WAL view stays pinned.
			if err := r.Publish(ctx, func(*sql.Conn) ([]byte, error) { return nil, nil }, func([]byte) error { return nil }); err != nil {
				return nil, err
			}
			if _, err := f.external.Exec("BEGIN IMMEDIATE; ROLLBACK"); err != nil {
				return nil, err
			}
			if _, err := f.main.Exec("UPDATE data SET value='updated'"); err != nil {
				return nil, err
			}
			var pinned string
			if err := readPreparedValue(c, &pinned); err != nil || pinned != "original" {
				t.Fatal(pinned, err)
			}
		}
		return []byte(value), nil
	}, func(b []byte) error {
		emits++
		if string(b) != "updated" {
			t.Fatalf("stale body %q", b)
		}
		if _, e := f.external.Exec("BEGIN IMMEDIATE"); e == nil {
			t.Fatal("enqueue released authority")
		}
		return nil
	})
	if err != nil || reads != 2 || emits != 1 {
		t.Fatal(reads, emits, err)
	}
}

func TestPreparedPublicationRejectsChangedAuthority(t *testing.T) {
	for _, change := range []string{"quarantine", "foreign-committed", "foreign-gap", "crash-gap", "tamper", "aba", "cancel"} {
		t.Run(change, func(t *testing.T) {
			f, r := preparedFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if _, err := f.authority.Write(ctx, f.main, []Revocation{Source{"scene", "one"}}, 1, noMutation); err != nil {
				t.Fatal(err)
			}
			reads, emits := 0, 0
			err := r.PublishPrepared(ctx, func(*WorkingSetReadSession) ([]byte, error) {
				reads++
				var err error
				switch change {
				case "quarantine":
					_, err = f.main.Exec("UPDATE recovery_gate SET value=json_set(value,'$.state','quarantine')")
				case "foreign-gap", "foreign-committed":
					external, e := OpenWriter(ctx, f.gate.Authority)
					if e != nil {
						t.Fatal(e)
					}
					defer external.Close()
					if change == "foreign-committed" {
						_, err = external.Write(ctx, f.main, []Revocation{Source{"scene", "two"}}, 1, noMutation)
					} else {
						head, e := external.Head(ctx)
						if e != nil {
							t.Fatal(e)
						}
						_, err = external.Append(ctx, Source{"scene", "two"}, head, false)
					}
				case "crash-gap":
					interrupted := errors.New("main ACK interrupted")
					err = f.authority.WithWriteSession(ctx, f.main, func(tx *WriteSession) error {
						if _, e := tx.AppendIntent(Source{"scene", "two"}); e != nil {
							return e
						}
						return interrupted
					})
					if !errors.Is(err, interrupted) {
						t.Fatal(err)
					}
					err = nil
				case "tamper":
					_, err = f.external.Exec("UPDATE revocations SET payload='{}' WHERE sequence=1")
				case "aba":
					_, err = f.external.Exec("UPDATE identity SET format=2; UPDATE identity SET format=1")
				case "cancel":
					cancel()
				}
				if err != nil {
					t.Fatal("fixture transition failed", err)
				}
				return []byte("must not escape"), nil
			}, func([]byte) error { emits++; return nil })
			if err == nil || reads != 1 || emits != 0 {
				t.Fatal("published obsolete result", reads, emits, err)
			}
			if change == "tamper" && !strings.Contains(err.Error(), "chain_invalid") {
				t.Fatal(err)
			}
			if change == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if r.main.Stats().InUse != 0 {
				t.Fatal("main checkout leaked")
			}
			if _, e := f.external.Exec("BEGIN IMMEDIATE; ROLLBACK"); e != nil {
				t.Fatal("authority reservation leaked", e)
			}
		})
	}
}

func TestPreparedWorkingSetClosesBeforeEnqueueOnce(t *testing.T) {
	f, r := preparedFixture(t)
	ctx := t.Context()
	var held *WorkingSetReadSession
	var rows *WorkingSetReadRows
	reads, emits := 0, 0
	sinkErr := errors.New("synthetic sink failure")
	err := r.PublishPrepared(ctx, func(s *WorkingSetReadSession) ([]byte, error) {
		reads++
		held = s
		var err error
		rows, err = s.Query("SELECT value FROM main.data")
		if err != nil || !rows.Next() {
			t.Fatal(err)
		}
		var value string
		err = rows.Scan(&value)
		return []byte(value), err
	}, func(b []byte) error {
		emits++
		if !errors.Is(held.CheckScope(), sql.ErrTxDone) || !errors.Is(rows.Err(), sql.ErrTxDone) || string(b) != "original" {
			t.Fatal("expired scope or key invalid", string(b))
		}
		return sinkErr
	})
	if !errors.Is(err, sinkErr) || reads != 1 || emits != 1 {
		t.Fatal(reads, emits, err)
	}
	if _, err = f.main.Exec("UPDATE recovery_gate SET value=json_set(value,'$.state','quarantine')"); err != nil {
		t.Fatal(err)
	}
	err = r.PublishPrepared(ctx, func(*WorkingSetReadSession) ([]byte, error) { reads++; return nil, nil }, func([]byte) error { emits++; return nil })
	if err == nil || reads != 1 || emits != 1 {
		t.Fatal("invalid initial gate reached callback", reads, emits, err)
	}
}

func TestPreparedLocalAppendRecomputesAtAcknowledgedHead(t *testing.T) {
	for _, gap := range []bool{false, true} {
		f, r := preparedFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		started, finished := make(chan struct{}), make(chan error, 1)
		reads, emits := 0, 0
		err := r.PublishPrepared(ctx, func(c *WorkingSetReadSession) ([]byte, error) {
			reads++
			var value string
			if e := readPreparedValue(c, &value); e != nil {
				return nil, e
			}
			if reads == 1 {
				go func() {
					finished <- f.authority.WithWriteSession(ctx, f.main, func(tx *WriteSession) error {
						for _, id := range []string{"one", "two"} {
							if _, e := tx.AppendIntent(Source{"scene", id}); e != nil {
								return e
							}
						}
						if _, e := tx.Exec("UPDATE data SET value='current'"); e != nil {
							return e
						}
						close(started)
						if gap {
							// Force the final read to overlap a pending, local ACK.
							select {
							case <-time.After(60 * time.Millisecond):
							case <-ctx.Done():
								return ctx.Err()
							}
						}
						return nil
					})
				}()
				select {
				case <-started:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if !gap {
					if e := <-finished; e != nil {
						t.Fatal(e)
					}
				}
			}
			return []byte(value), nil
		}, func(body []byte) error {
			emits++
			if string(body) != "current" {
				t.Fatalf("stale %q", body)
			}
			return nil
		})
		if gap {
			if e := <-finished; e != nil {
				t.Fatal(e)
			}
		}
		cancel()
		if err != nil || reads != 2 || emits != 1 {
			t.Fatal(gap, reads, emits, err)
		}
	}
}
