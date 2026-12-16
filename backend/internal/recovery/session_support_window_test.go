package recovery

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestStableSupportReadSeesOwnedMainAndReleasesAuthority(t *testing.T) {
	f := newWriterFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var retained *WorkingSetReadSession
	err := f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
		if _, e := s.Exec("UPDATE data SET value='ordinary edit'"); e != nil {
			return e
		}
		used, e := s.WithStableSupportRead(func(scope *WorkingSetReadSession) error {
			retained = scope
			h, e := f.authority.Head(ctx)
			if e != nil || h != f.gate.Head {
				t.Fatalf("sidecar validation was not independently available: %+v %v", h, e)
			}
			var got string
			if e := readPreparedValue(scope, &got); e != nil || got != "ordinary edit" {
				t.Fatalf("did not see same uncommitted main: %q %v", got, e)
			}
			if e := s.CheckBinding(f.authority, f.main); e == nil {
				t.Fatal("ordinary owner should remain suspended during this pure read")
			}
			return nil
		})
		if e != nil || !used {
			t.Fatalf("support window not used: %v %v", used, e)
		}
		if e := retained.CheckScope(); e != sql.ErrTxDone {
			t.Fatalf("retained read still live: %v", e)
		}
		_, e = s.Exec("UPDATE data SET value='ordinary authorized write after analysis'")
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if e := f.main.QueryRow("SELECT value FROM data").Scan(&got); e != nil || got != "ordinary authorized write after analysis" {
		t.Fatalf("write owner did not recover normal guard: %q %v", got, e)
	}
}

func TestStableSupportReadKeepsExistingReadWitnessPath(t *testing.T) {
	f := newWriterFixture(t)
	var witness *ReadWitness
	err := f.authority.WithWriteSession(t.Context(), f.main, func(s *WriteSession) error {
		var e error
		witness, e = s.CaptureReadWitness(func() error {
			used, e := s.WithStableSupportRead(func(_ *WorkingSetReadSession) error {
				t.Fatal("could bypass ordinary witness capture")
				return nil
			})
			if used || e != nil {
				t.Fatalf("unexpected optimization in witness capture: %v %v", used, e)
			}
			rows, e := s.Query("SELECT value FROM main.data")
			if e != nil {
				return e
			}
			return rows.Close()
		})
		return e
	})
	if err != nil || witness == nil || len(witness.queries) < 2 {
		t.Fatalf("ordinary SELECT witness was not captured: %v %v", witness, err)
	}
}

// A scoped read may end early without producing a usable projection. The
// normal nested writer must remain valid after the scope physically retires.
func TestStableSupportReadNestedSavepointRetiresCallback(t *testing.T) {
	f := newWriterFixture(t)
	stop := errors.New("ordinary analysis stopped")
	e := f.authority.WithWriteSession(t.Context(), f.main, func(root *WriteSession) error {
		return root.WithSavepoint(func(child *WriteSession) error {
			if _, e := child.Exec("UPDATE data SET value='ordinary nested edit'"); e != nil {
				return e
			}
			var retained *WorkingSetReadSession
			used, e := child.WithStableSupportRead(func(read *WorkingSetReadSession) error {
				retained = read
				var found string
				if e := readPreparedValue(read, &found); e != nil || found != "ordinary nested edit" {
					t.Fatalf("nested view lost uncommitted data: %q %v", found, e)
				}
				return stop
			})
			if !used || !errors.Is(e, stop) || retained.CheckScope() != sql.ErrTxDone {
				t.Fatalf("early read callback escaped its scope: used=%t err=%v", used, e)
			}
			used, e = child.WithStableSupportRead(func(read *WorkingSetReadSession) error {
				var found string
				if e := readPreparedValue(read, &found); e != nil || found != "ordinary nested edit" {
					t.Fatalf("resumed nested view lost data: %q %v", found, e)
				}
				return nil
			})
			if !used || e != nil {
				t.Fatalf("resumed ordinary projection: used=%t err=%v", used, e)
			}
			return child.AssertReady()
		})
	})
	if e != nil {
		t.Fatal(e)
	}
}
