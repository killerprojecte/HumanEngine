package recovery

import (
	"database/sql"
	"errors"
	"testing"
)

// A pure projection may return a previously observed error. Its valid
// receipt belongs to that other publication, not the current read or emit.
func TestPreparedNeverReplaysCallbackReceipt(t *testing.T) {
	f, r := preparedFixture(t)
	ctx := t.Context()
	var gap error
	err := f.authority.WithWriteSession(ctx, f.main, func(s *WriteSession) error {
		if _, e := s.AppendIntent(Source{"s", "receipt"}); e != nil {
			return e
		}
		gap = r.Publish(ctx, func(*sql.Conn) ([]byte, error) { t.Fatal("read in gap"); return nil, nil }, func([]byte) error { t.Fatal("emit in gap"); return nil })
		return nil
	})
	if err != nil || !r.AwaitLocalIntent(ctx, gap) {
		t.Fatal(err, gap)
	}
	for _, stage := range []string{"initial", "recompute", "emit"} {
		t.Run(stage, func(t *testing.T) {
			reads, offers := 0, 0
			err := r.PublishPrepared(ctx, func(*WorkingSetReadSession) ([]byte, error) {
				reads++
				if stage == "recompute" && reads == 1 {
					_, e := f.main.Exec("UPDATE data SET value='newer'")
					return []byte("first"), e
				}
				if stage == "emit" {
					return []byte("ready"), nil
				}
				return nil, gap
			}, func([]byte) error { offers++; return gap })
			wantReads, wantOffers := 1, 0
			if stage == "recompute" {
				wantReads = 2
			}
			if stage == "emit" {
				wantOffers = 1
			}
			if !errors.Is(err, gap) || reads != wantReads || offers != wantOffers {
				t.Fatal(reads, offers, err)
			}
		})
	}
}
