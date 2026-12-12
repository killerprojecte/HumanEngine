package memoryservice

import (
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
)

func TestWorkspaceStateBatchPreservesFirstLegacyBeforeCorruption(t *testing.T) {
	f := scopedSetup(t)
	_, err := f.main.Exec("INSERT INTO memory_assertion_state VALUES ('bad','corrupt',0,0), ('live',7,3,0), ('deleted',2,0,1), (?,9,0,0)", "live\x00second")
	exposureMust(t, err)
	exposureMust(t, f.store.Read(t.Context(), func(r *assertions.Reader) error {
		legacy, bad := epObj("id", "legacy"), epObj("id", "bad")
		if _, ready, err := workspaceRankedReferences(r, []*Object{legacy, bad}); ready || err != nil {
			t.Fatalf("legacy state ahead of bad state: %v %v", ready, err)
		}
		if _, _, err := workspaceRankedReferences(r, []*Object{bad, legacy}); err == nil {
			t.Fatal("failed to report reached state corruption")
		}
		live := epObj("id", "live")
		got, ready, err := workspaceRankedReferences(r, []*Object{live, epObj("id", "deleted"), epObj("id", "live\x00second"), live})
		if err != nil || !ready || len(got) != 3 ||
			got[0] != (Reference{ID: "live", Version: 7, DeletionEpoch: 3}) ||
			got[1] != (Reference{ID: "live\x00second", Version: 9}) || got[2] != got[0] {
			t.Fatalf("ordered state batch: %v %v %v", got, ready, err)
		}
		return nil
	}))
}
