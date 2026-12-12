package recovery

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestLocalGapRetainsExactFlight(t *testing.T) {
	for _, shape := range []string{"same-root", "next-root", "same-owner-different-reader", "foreign", "rollback", "wrong-owner"} {
		t.Run(shape, func(t *testing.T) {
			f, p := preparedFixture(t)
			if _, e := AuthorityPath(f.mainPath, f.gate.Authority); e != nil {
				t.Fatal(e)
			}
			ctx := t.Context()
			var gap error
			capture := func() {
				gap = p.Publish(ctx, func(*sql.Conn) ([]byte, error) { t.Fatal("read in uncommitted gap"); return nil, nil }, func([]byte) error { t.Fatal("emitted in gap"); return nil })
				if gap == nil || gap.Error() != "recovery_authority_head_changed" {
					t.Fatal(gap)
				}
			}
			second := func(s *WriteSession) error { _, e := s.AppendIntent(Source{"s", "two"}); return e }
			if shape == "foreign" {
				outside, e := OpenWriter(ctx, f.gate.Authority)
				if e != nil {
					t.Fatal(e)
				}
				defer outside.Close()
				_, e = outside.Append(ctx, Source{"s", "one"}, f.gate.Head, false)
				if e != nil {
					t.Fatal(e)
				}
				capture()
			} else {
				e := f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
					if _, e := s.AppendIntent(Source{"s", "one"}); e != nil {
						return e
					}
					capture()
					if shape == "same-root" {
						return second(s)
					}
					if shape == "rollback" {
						return sql.ErrTxDone
					}
					return nil
				})
				if e != nil && !(shape == "rollback" && errors.Is(e, sql.ErrTxDone)) {
					t.Fatal(e)
				}
				if shape == "next-root" {
					if e := f.authority.WithWriteSession(ctx, f.main, second); e != nil {
						t.Fatal(e)
					}
				}
				if shape == "same-owner-different-reader" {
					q, err := NewReadPublisher(ctx, f.main, f.authority)
					if err != nil {
						t.Fatal(err)
					}
					defer q.CloseAndWait(context.Background())
					p = q
				}
				if shape == "wrong-owner" {
					other, q := preparedFixture(t)
					if e := other.authority.WithWriteSession(ctx, other.main, func(s *WriteSession) error { _, e := s.AppendIntent(Source{"s", "one"}); return e }); e != nil {
						t.Fatal(e)
					}
					p = q
				}
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if p.AwaitLocalIntent(cancelled, gap) {
				t.Fatal("canceled caller accepted")
			}
			want := shape == "same-root" || shape == "next-root"
			if got := p.AwaitLocalIntent(ctx, gap); got != want {
				t.Fatalf("recognized local committed gap: %t want %t", got, want)
			}
		})
	}
}

func TestLocalGapRejectsWriterReentry(t *testing.T) {
	f, p := preparedFixture(t)
	raw, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ctx, release, e := f.authority.OperationContext(raw, f.main)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	err := f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
		if _, e := s.AppendIntent(Source{"s", "reentry"}); e != nil {
			return e
		}
		gap := p.Publish(ctx, func(*sql.Conn) ([]byte, error) { t.Fatal("read in writer gap"); return nil, nil }, func([]byte) error { t.Fatal("emitted in writer gap"); return nil })
		if gap == nil || gap.Error() != "recovery_authority_head_changed" {
			t.Fatal(gap)
		}
		if p.AwaitLocalIntent(ctx, gap) || ctx.Err() != nil {
			t.Fatal("waited on active transaction")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
