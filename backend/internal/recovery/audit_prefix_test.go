package recovery

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

func TestLedgerReauditChecksEveryLinkAndValidatesUnprovenEvents(t *testing.T) {
	for _, change := range []string{"middle", "new", "fork", "rewind", "valid-fork"} {
		t.Run(change, func(t *testing.T) {
			f := newWriterFixture(t)
			ctx := t.Context()
			h := f.gate.Head
			for _, id := range []string{"one", "two", "three"} {
				var e error
				h, e = f.authority.Append(ctx, Source{"scene", id}, h, false)
				if e != nil {
					t.Fatal(e)
				}
			}
			reviewer, e := Open(ctx, f.gate.Authority)
			if e != nil {
				t.Fatal(e)
			}
			defer reviewer.Close()
			if got, e := reviewer.Head(ctx); e != nil || got != h {
				t.Fatal(got, e)
			}
			tx, e := f.external.Begin()
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback()
			appendRow := func(payload string) {
				previous := h.Hash
				h.Sequence++
				sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s|%s", h.InstanceID, h.Sequence, previous, payload)))
				h.Hash = hex.EncodeToString(sum[:])
				if _, e := tx.Exec("INSERT INTO revocations VALUES(?,?,?,?)", h.Sequence, previous, payload, h.Hash); e != nil {
					t.Fatal(e)
				}
			}
			want := "recovery_event_domain_not_migrated"
			switch change {
			case "middle":
				// Keep both the previously audited tip and a valid new suffix.
				// The old bytes still have to agree with every intermediate hash.
				if _, e := tx.Exec("UPDATE revocations SET payload='{}' WHERE sequence=2"); e != nil {
					t.Fatal(e)
				}
				appendRow(`{"kind":"source","sceneId":"s","messageId":"valid"}`)
				want = "recovery_chain_invalid"
			case "new":
				appendRow(`{"kind":"unsupported"}`)
			default:
				if _, e := tx.Exec("DELETE FROM revocations"); e != nil {
					t.Fatal(e)
				}
				h = f.gate.Head
				if change == "valid-fork" {
					appendRow(`{"kind":"source","sceneId":"s","messageId":"new"}`)
					want = ""
				} else {
					appendRow(`{"kind":"unsupported"}`)
				}
				if change != "rewind" {
					appendRow(`{"kind":"source","sceneId":"s","messageId":"2"}`)
					appendRow(`{"kind":"source","sceneId":"s","messageId":"3"}`)
				}
			}
			if e = tx.Commit(); e != nil {
				t.Fatal(e)
			}
			got, e := reviewer.Head(ctx)
			if want == "" {
				if e != nil || got != h {
					t.Fatal("valid fork failed full audit", got, e)
				}
			} else if e == nil || !strings.Contains(e.Error(), want) {
				t.Fatal("audit accepted changed ledger", got, e)
			}
			if reviewer.Scans() != 2 {
				t.Fatal("external change did not force one audit")
			}
		})
	}
}
