package assertions

import "github.com/killerprojecte/HumanEngine/backend/internal/recovery"

// IndexCoverageAfterRefresh counts only the already validated population,
// joining vectors by the selected generation rather than building an ID map.
func (r *Reader) IndexCoverageAfterRefresh(space string) (eligible, indexed int, err error) {
	if err = r.ready(); err != nil {
		return
	}
	query := "SELECT count(*),0 FROM memories m"
	var args []any
	if space != "" {
		query = "SELECT count(*),count(v.memory_id) FROM memories m LEFT JOIN memory_vectors v ON v.memory_id=m.id AND v.space_id=?"
		args = []any{space}
	}
	_, err = r.one(query+" WHERE "+recovery.IndexableAfterRefresh, args, &eligible, &indexed)
	return
}
