package recovery

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func warmReadyLookups(t *testing.T, s *WriteSession, want Head) {
	t.Helper()
	for range 12 {
		if h, e := s.ReadyHead(); e != nil || h != want {
			t.Fatalf("verified head %+v, want %+v: %v", h, want, e)
		}
	}
	if s.readiness.main == nil || s.readiness.identity == nil || s.readiness.data == nil || s.readiness.schema == nil {
		t.Fatal("test did not reach repeated lookup path")
	}
}

func TestRepeatedReadinessAuditsEveryLedgerChange(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "external", true: "own-connection"}[same], func(t *testing.T) {
			f := newWriterFixture(t)
			ctx := context.Background()
			change := func(q string) error {
				if same {
					a := f.authority
					a.mu.Lock()
					defer a.mu.Unlock()
					_, e := a.conn.ExecContext(ctx, q)
					return e
				}
				_, e := f.external.ExecContext(ctx, q)
				return e
			}
			if e := f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
				warmReadyLookups(t, s, f.gate.Head)
				scans := f.authority.Scans()
				if e := change("CREATE TABLE probe (id INTEGER)"); e != nil {
					return e
				}
				if e := s.AssertReady(); e != nil {
					return e
				}
				if f.authority.Scans() <= scans {
					t.Fatal("schema change escaped audit")
				}
				scans = f.authority.Scans()
				if e := change("UPDATE identity SET format=2; UPDATE identity SET format=1"); e != nil {
					return e
				}
				if e := s.AssertReady(); e != nil {
					return e
				}
				if f.authority.Scans() <= scans {
					t.Fatal("ABA escaped audit")
				}
				if e := change("UPDATE identity SET format=2"); e != nil {
					return e
				}
				if e := s.AssertReady(); e == nil || !strings.Contains(e.Error(), "recovery_format_unsupported") {
					t.Fatalf("bad ledger accepted: %v", e)
				}
				if e := change("UPDATE identity SET format=1"); e != nil {
					return e
				}
				return s.AssertReady()
			}); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestRepeatedReadinessExternalAppendAndScope(t *testing.T) {
	f := newWriterFixture(t)
	ctx := context.Background()
	other, e := OpenWriter(ctx, f.gate.Authority)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	var retained *WriteSession
	e = f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
		retained = s
		warmReadyLookups(t, s, f.gate.Head)
		if e := s.WithSavepoint(func(child *WriteSession) error {
			if e := s.AssertReady(); e == nil {
				t.Fatal("parent not suspended")
			}
			warmReadyLookups(t, child, f.gate.Head)
			return child.RequireReader(2)
		}); e != nil {
			return e
		}
		if e := s.AssertReady(); e != nil || s.readiness.decoded.MinimumReader != 2 {
			t.Fatal("old main gate", e)
		}
		h, e := s.AppendIntent(Source{"scene", "own"})
		if e != nil {
			return e
		}
		warmReadyLookups(t, s, h)
		if _, e = other.Append(ctx, Source{"scene", "external"}, h, false); e != nil {
			return e
		}
		if e = s.AssertReady(); e == nil || !strings.Contains(e.Error(), "recovery_authority_head_changed") {
			t.Fatalf("unexpected gap: %v", e)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if e = retained.AssertReady(); !errors.Is(e, sql.ErrTxDone) || retained.readiness != (readyStatements{}) {
		t.Fatal("capability escaped", e)
	}
}
func TestRepeatedReadinessRollbackAndCancel(t *testing.T) {
	f := newWriterFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
		warmReadyLookups(t, s, f.gate.Head)
		abort := errors.New("abort child")
		if e := s.WithSavepoint(func(child *WriteSession) error {
			if _, e := child.AppendIntent(Source{"scene", "rolled-back"}); e != nil {
				return e
			}
			return abort
		}); !errors.Is(e, abort) {
			return e
		}
		if e := s.AssertReady(); e == nil || !strings.Contains(e.Error(), "recovery_authority_head_changed") {
			t.Fatalf("main rollback hid sidecar advance: %v", e)
		}
		cancel()
		return s.AssertReady()
	})
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
