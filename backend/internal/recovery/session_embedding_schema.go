package recovery

const embeddingRebuildStorageDDL = `CREATE TABLE IF NOT EXISTS embedding_rebuild_items (
      job_id TEXT NOT NULL, memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
      content_hash TEXT NOT NULL, PRIMARY KEY(job_id,memory_id)
    )`

// EnsureEmbeddingRebuildSchema owns the source's derived checkpoint table.
func (s *WriteSession) EnsureEmbeddingRebuildSchema() error {
	if err := s.AssertReady(); err != nil {
		return err
	}
	return s.WithSavepoint(func(child *WriteSession) error { return child.schema(embeddingRebuildStorageDDL) })
}

// Keep the expression identical in the derived index and its consumers.
// Class 1: eligible manual record without a proof traversal.
// Class 2: verified; the lifecycle owner must check support before counting.
// Class 3: verified internal records or malformed roots. Never count these,
// but surface them to the normal invalidation/integrity path. All other rows
// are class 0. Falsy internalUse values match JavaScript, including 0 and "".
const indexPopulationClass = `CASE
    WHEN json_valid(value)=0 THEN 3
    WHEN json_type(value)<>'object' THEN 3
    WHEN COALESCE(json_extract(value,'$.status'),'') NOT IN ('active','disputed') THEN 0
    WHEN json_extract(value,'$.lineageStatus')='verified' THEN
        CASE WHEN COALESCE(json_extract(value,'$.internalUse'),0) IN (0,'') THEN 2 ELSE 3 END
    WHEN json_extract(value,'$.origin')='manual'
        AND COALESCE(json_extract(value,'$.lineageStatus'),'')<>'quarantined'
        AND COALESCE(json_extract(value,'$.internalUse'),0) IN (0,'') THEN 1
    ELSE 0 END`

const (
	// IndexableAfterRefresh is exact only after support validation on this snapshot.
	IndexableAfterRefresh    = indexPopulationClass + " IN (1,2)"
	SupportRefreshCandidates = indexPopulationClass + " IN (2,3)"
)

// EnsureIndexPopulation stores only a deterministic row-local projection.
// No proof, model permission, time window or source-recall result is persisted.
func (s *WriteSession) EnsureIndexPopulation() error {
	if err := s.AssertReady(); err != nil {
		return err
	}
	return s.schema("CREATE INDEX IF NOT EXISTS memory_embedding_population ON memories(" + indexPopulationClass + ",id)")
}
