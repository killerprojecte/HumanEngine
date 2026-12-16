package recovery

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

// Real WAL views and acknowledged writes. The worker makes a normal commit
// and an independent read through the same owner between projections.
// There is no time-based overlap, external intervention or retry on error.
func TestWorkspaceRepinCurrentSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writes []bool // true = signed append, false = main-only
	}{{"unchanged", nil}, {"main", []bool{false}}, {"signed", []bool{true}}, {"mixed", []bool{true, false}}, {"twice", []bool{true, true}}} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := preparedFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			values := []string{"original", "one", "two"}
			var seen, emitted []string
			err := r.PublishPrepared(WithWorkspaceRepin(ctx), func(s *WorkingSetReadSession) ([]byte, error) {
				var v string
				if e := readPreparedValue(s, &v); e != nil {
					return nil, e
				}
				pos := len(seen)
				seen = append(seen, v)
				if pos < len(tc.writes) {
					next := values[pos+1]
					// This worker must be able to use both the physical sidecar and
					// the publisher's private lock while the old WAL view stays stable.
					result := make(chan error, 1)
					go func() {
						var intents []Revocation
						if tc.writes[pos] {
							intents = []Revocation{Source{"s", next}}
						}
						_, e := f.authority.Write(ctx, f.main, intents, 1, func(tx *MainMutation) error {
							_, e := tx.Exec("UPDATE data SET value=?", next)
							return e
						})
						if e == nil {
							e = r.Publish(ctx, func(c *sql.Conn) ([]byte, error) {
								var actual string
								x := c.QueryRowContext(ctx, "SELECT value FROM main.data").Scan(&actual)
								return []byte(actual), x
							}, func(b []byte) error {
								if string(b) != next {
									return fmt.Errorf("independent read=%q, want %q", b, next)
								}
								return nil
							})
						}
						result <- e
					}()
					if e := <-result; e != nil {
						return nil, e
					}
					var pinned string
					if e := readPreparedValue(s, &pinned); e != nil {
						return nil, e
					}
					if pinned != v {
						return nil, fmt.Errorf("view changed from %q to %q", v, pinned)
					}
				}
				return []byte(v), nil
			}, func(b []byte) error { emitted = append(emitted, string(b)); return nil })
			n := len(tc.writes)
			if err != nil || !slices.Equal(seen, values[:n+1]) || !slices.Equal(emitted, values[n:n+1]) || r.main.Stats().InUse != 0 {
				t.Fatalf("seen=%v emitted=%v borrowed=%d err=%v", seen, emitted, r.main.Stats().InUse, err)
			}
		})
	}
}
