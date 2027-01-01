package messagerelations

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestMessageRelationsTopologicalNeighborhood(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "rel.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	st, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordInbound(ctx, Row{SceneID: "s1", MessageID: "m1", SenderID: "u1", SentAtMS: 1000}); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTurnAndDeliveries(ctx, "s1", "turn-1", []string{"m1"}, []DeliveryBinding{{MessageID: "b1", SentAtMS: 1200}}); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	nb, err := ReadNeighborhoodOn(ctx, conn, "s1", "b1")
	if err != nil {
		t.Fatal(err)
	}
	if nb.Item == nil || nb.QuotedParent == nil || nb.QuotedParent.MessageID != "m1" || nb.TurnID != "turn-1" {
		t.Fatalf("unexpected reply neighborhood: %+v", nb)
	}
	parentNB, err := ReadNeighborhoodOn(ctx, conn, "s1", "m1")
	if err != nil || len(parentNB.Replies) != 1 || parentNB.Replies[0].MessageID != "b1" {
		t.Fatalf("unexpected parent neighborhood: %+v err=%v", parentNB, err)
	}
}
