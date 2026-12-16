package memoryservice

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
)

// A gap error reappearing from a callback is not permission to re-run that
// callback. Use an actual earlier ACK receipt, not an error with the same text.
func TestBoundSnapshotsNeverReplayOrTrustForeignGap(t *testing.T) {
	for _, kind := range []string{"read", "sink", "foreign", "rolled-back"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			s, f := serviceSetup(t)
			p, err := recovery.NewReadPublisher(ctx, f.main, f.recovery)
			exposureMust(t, err)
			t.Cleanup(func() { exposureMust(t, p.CloseAndWait(context.Background())) })
			assertionsRead, err := f.store.BindPublishedRead(p)
			exposureMust(t, err)
			plansRead, err := s.d.Commitments.BindPublishedCurrent(p, f.store, s.d.Authority)
			exposureMust(t, err)
			source := recovery.Source{SceneID: "s", MessageID: "recall"}
			var gap error
			if kind == "foreign" {
				g, e := recovery.ReadGate(ctx, f.main)
				exposureMust(t, e)
				owner, e := recovery.OpenWriter(ctx, g.Authority)
				exposureMust(t, e)
				_, e = owner.Append(ctx, source, g.Head, false)
				exposureMust(t, e)
				exposureMust(t, owner.Close())
			} else {
				err = f.recovery.WithWriteSession(ctx, f.main, func(tx *recovery.WriteSession) error {
					if _, e := tx.AppendIntent(source); e != nil {
						return e
					}
					gap = p.Publish(ctx, func(*sql.Conn) ([]byte, error) { t.Fatal("observed uncommitted data"); return nil, nil }, func([]byte) error { return nil })
					if kind == "rolled-back" {
						return sql.ErrTxDone
					}
					_, e := tx.Exec("INSERT INTO recall_tombstones VALUES('s','recall','recalled')")
					return e
				})
				if kind == "rolled-back" {
					if !errors.Is(err, sql.ErrTxDone) || p.AwaitLocalIntent(ctx, gap) {
						t.Fatal("rollback treated as an ACK", err)
					}
				} else if err != nil || !p.AwaitLocalIntent(ctx, gap) {
					t.Fatal("fixture failed to capture a local ACK", err)
				}
			}
			for _, plans := range []bool{false, true} {
				reads, offers := 0, 0
				read := func() ([]byte, error) {
					reads++
					if kind == "read" {
						return nil, gap
					}
					return []byte("current"), nil
				}
				emit := func([]byte) error { offers++; return gap }
				if plans {
					err = plansRead(ctx, func(*assertions.Reader, commitments.Context) (bool, error) { return true, nil }, func(*assertions.Reader, *commitments.ReadService, commitments.PublicationQuery) ([]byte, error) {
						return read()
					}, emit)
				} else {
					err = assertionsRead(ctx, func(*assertions.Reader) ([]byte, error) { return read() }, emit)
				}
				if err == nil || ctx.Err() != nil {
					t.Fatal("unexpected success or timeout", err)
				}
				switch kind {
				case "read", "sink":
					if !errors.Is(err, gap) || reads != 1 || (kind == "sink" && offers != 1) || (kind == "read" && offers != 0) {
						t.Fatal(plans, reads, offers, err)
					}
				default:
					if reads != 0 || offers != 0 || err.Error() != "recovery_authority_head_changed" {
						t.Fatal(plans, reads, offers, err)
					}
				}
			}
		})
	}
}
