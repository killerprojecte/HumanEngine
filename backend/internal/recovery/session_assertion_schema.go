package recovery

// These statements are the fixed schema from memory/storage/assertion-history.ts.
// Keeping them here allows domain initialization without giving caller SQL DDL
// or transaction-control authority. Read-only history construction never calls
// this capability.
const assertionHistoryDDL = `CREATE TABLE IF NOT EXISTS memory_assertion_state (
 assertion_id TEXT PRIMARY KEY, version INTEGER NOT NULL,
 deletion_epoch INTEGER NOT NULL, deleted INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS memory_assertion_revisions (
 assertion_id TEXT NOT NULL REFERENCES memory_assertion_state(assertion_id),
 version INTEGER NOT NULL, scope_key TEXT NOT NULL, recorded_at TEXT,
 idempotency_key TEXT, payload_hash TEXT, value TEXT,
 PRIMARY KEY(assertion_id,version), UNIQUE(assertion_id,idempotency_key)
);
CREATE TABLE IF NOT EXISTS memory_assertion_revision_sources (
 assertion_id TEXT NOT NULL, version INTEGER NOT NULL,
 scene_id TEXT NOT NULL, message_id TEXT NOT NULL,
 PRIMARY KEY(assertion_id,version,scene_id,message_id),
 FOREIGN KEY(assertion_id,version) REFERENCES memory_assertion_revisions(assertion_id,version) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS memory_assertion_revision_parents (
 assertion_id TEXT NOT NULL, version INTEGER NOT NULL, parent_id TEXT NOT NULL,
 PRIMARY KEY(assertion_id,version,parent_id),
 FOREIGN KEY(assertion_id,version) REFERENCES memory_assertion_revisions(assertion_id,version) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS memory_assertion_revision_parent_lookup
 ON memory_assertion_revision_parents(parent_id,assertion_id);
CREATE INDEX IF NOT EXISTS memory_assertion_revision_source_lookup
 ON memory_assertion_revision_sources(scene_id,message_id);
CREATE INDEX IF NOT EXISTS memory_assertion_revision_scope
 ON memory_assertion_revisions(scope_key,assertion_id);`

const assertionParentBackfill = `INSERT OR IGNORE INTO memory_assertion_revision_parents(assertion_id,version,parent_id)
 SELECT revision.assertion_id,revision.version,parent.value
 FROM memory_assertion_revisions AS revision,
 json_each(revision.value,'$.supports') AS support,
 json_each(support.value,'$.parents') AS parent
 WHERE revision.value IS NOT NULL AND parent.type='text'`

// EnsureAssertionHistorySchema initializes or migrates history atomically in
// the caller's transaction. Parent backfill runs only if the parent table was
// absent before this call, matching the source constructor's migration marker.
func (s *WriteSession) EnsureAssertionHistorySchema() error {
	if err := s.AssertReady(); err != nil {
		return err
	}
	return s.WithSavepoint(func(child *WriteSession) error {
		child.mu.Lock()
		defer child.mu.Unlock()
		if err := child.check(); err != nil {
			return err
		}
		var exists bool
		err := child.conn.QueryRowContext(child.ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='memory_assertion_revision_parents')").Scan(&exists)
		if err != nil {
			return child.after(err)
		}
		if err = child.schemaLocked(assertionHistoryDDL); err != nil || exists {
			return err
		}
		_, err = child.conn.ExecContext(child.ctx, assertionParentBackfill)
		return child.after(err)
	})
}

// DirectoryProofFreeSQL distinguishes only unconditional manual roots. The
// same expression is used by the directory query and its two partial indexes.
const DirectoryProofFreeSQL = `CASE WHEN json_valid(value) THEN COALESCE((
        json_extract(value,'$.origin')='manual'
        AND COALESCE(json_extract(value,'$.lineageStatus'),'') NOT IN ('verified','quarantined')
        AND json_extract(value,'$.status') IN ('active','disputed')
        AND json_type(value,'$.sources')='array' AND json_array_length(value,'$.sources')=0
        AND json_type(value,'$.validFrom') IS NULL AND json_type(value,'$.validUntil') IS NULL
        AND json_extract(value,'$.internalUse') IS NULL
        AND json_extract(value,'$.scope.kind')='scene' AND json_type(value,'$.scope.sceneId')='text'
        AND json_type(value,'$.scope.personId')='text' AND json_extract(value,'$.scope.personId')<>''
),0) ELSE 0 END`

// ProfileShapeSQL gates the paged shortcut so malformed off-page records
// still take the ordinary profile codec, which fails closed.
const ProfileShapeSQL = `CASE WHEN json_valid(value) THEN COALESCE((
 json_type(value,'$.id')='text' AND json_extract(value,'$.id')=id
 AND json_extract(value,'$.scope.personId')=person_id
 AND json_extract(value,'$.kind') IN ('fact','claim','term','experience','summary')
 AND json_type(value,'$.content')='text'
 AND json_extract(value,'$.importance') IN ('low','medium','high')
 AND json_type(value,'$.confidence') IN ('integer','real')
 AND json_extract(value,'$.confidence') BETWEEN -1.7976931348623157e308 AND 1.7976931348623157e308
 AND json_type(value,'$.learnedAt')='text'
 AND json_type(value,'$.locked') IN ('false','true')
 AND COALESCE(json_type(value,'$.observedAt'),'text')='text'
 AND COALESCE(json_type(value,'$.occurredAt'),'text')='text'
 AND COALESCE(json_type(value,'$.supersedesId'),'text')='text'
 AND (json_type(value,'$.epistemicKind') IS NULL OR json_extract(value,'$.epistemicKind') IN ('explicit','reported','observed','inferred','hypothesis'))
 AND (json_type(value,'$.lineageStatus') IS NULL OR json_extract(value,'$.lineageStatus')='unverified')
),0) ELSE 0 END`

// WorkspaceCanonicalRankSQL admits fixed-width ASCII ISO timestamps and
// same-shape lowercase UUIDs, for which the pinned default ICU ordering
// matches binary comparison. All other stored formats retain native ordering.
const WorkspaceCanonicalRankSQL = `CASE WHEN json_valid(value) THEN COALESCE((
 json_type(value,'$.learnedAt')='text' AND
 json_extract(value,'$.learnedAt') GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9]Z' AND
 json_type(value,'$.id')='text' AND json_extract(value,'$.id')=id AND
 length(id)=36 AND substr(id,9,1)='-' AND substr(id,14,1)='-' AND
 substr(id,19,1)='-' AND substr(id,24,1)='-' AND
 length(replace(id,'-',''))=32 AND replace(id,'-','') NOT GLOB '*[^0-9a-f]*'
),0) ELSE 0 END`

// The sparse indexes contain one sortable boundary for each static timestamp,
// including records which the current SQL window hides. Never feed "now" or
// a relative date into an index. Zero means unknown: require a fenced read.
const PeopleFromSQL = `CASE WHEN json_valid(value) THEN CASE
 WHEN json_extract(value,'$.validFrom') IS NULL THEN NULL
 WHEN json_extract(value,'$.validFrom') GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9]Z' THEN COALESCE(julianday(json_extract(value,'$.validFrom')),0)
 ELSE 0 END ELSE 0 END`
const PeopleUntilSQL = `CASE WHEN json_valid(value) THEN CASE
 WHEN json_extract(value,'$.validUntil') IS NULL THEN NULL
 WHEN json_extract(value,'$.validUntil') GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9]Z' THEN COALESCE(julianday(json_extract(value,'$.validUntil')),0)
 ELSE 0 END ELSE 0 END`

const memoryStorageDDL = `CREATE TABLE IF NOT EXISTS memories (
 id TEXT PRIMARY KEY, scope_key TEXT NOT NULL, person_id TEXT,
 content TEXT NOT NULL, fingerprint TEXT NOT NULL UNIQUE, value TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS memories_scope ON memories(scope_key,person_id);
CREATE INDEX IF NOT EXISTS memories_scope_scan ON memories(scope_key);
CREATE INDEX IF NOT EXISTS memories_workspace_canonical ON memories(
 scope_key,json_extract(value,'$.learnedAt') DESC,id
) WHERE (` + WorkspaceCanonicalRankSQL + `)=1;
CREATE INDEX IF NOT EXISTS memories_workspace_other ON memories(scope_key,person_id)
 WHERE (` + WorkspaceCanonicalRankSQL + `)=0;
CREATE INDEX IF NOT EXISTS memories_people_from ON memories(scope_key,(` + PeopleFromSQL + `)) WHERE (` + PeopleFromSQL + `) IS NOT NULL;
CREATE INDEX IF NOT EXISTS memories_people_until ON memories(scope_key,(` + PeopleUntilSQL + `)) WHERE (` + PeopleUntilSQL + `) IS NOT NULL;
CREATE INDEX IF NOT EXISTS memories_directory_proof_free ON memories(
 scope_key,json_extract(value,'$.scope.sceneId'),json_extract(value,'$.scope.personId')
) WHERE (` + DirectoryProofFreeSQL + `)=1;
CREATE INDEX IF NOT EXISTS memories_directory_proof_needed ON memories(scope_key,person_id)
 WHERE (` + DirectoryProofFreeSQL + `)=0;
CREATE INDEX IF NOT EXISTS memories_profile_compat ON memories(scope_key,person_id)
 WHERE (` + DirectoryProofFreeSQL + `)=1 AND (` + ProfileShapeSQL + `)=0;
CREATE TABLE IF NOT EXISTS memory_sources (
 memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 scene_id TEXT NOT NULL, message_id TEXT NOT NULL, sender_id TEXT NOT NULL,
 PRIMARY KEY(memory_id,scene_id,message_id)
);
CREATE INDEX IF NOT EXISTS memory_source_lookup ON memory_sources(scene_id,message_id);
CREATE TABLE IF NOT EXISTS memory_deleted (fingerprint TEXT PRIMARY KEY, deleted_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS vector_spaces (id TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS memories_active_search ON memories(
 scope_key, person_id, json_extract(value,'$.kind')
) WHERE CASE WHEN json_valid(value) THEN COALESCE((
 json_extract(value,'$.internalUse') IS NULL
 AND COALESCE(json_extract(value,'$.lineageStatus'),'') != 'quarantined'
 AND json_extract(value,'$.status') IN ('active','disputed')
),0) ELSE 0 END = 1;
CREATE TABLE IF NOT EXISTS memory_vectors (
 memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 space_id TEXT NOT NULL REFERENCES vector_spaces(id) ON DELETE CASCADE,
 embedding BLOB NOT NULL, PRIMARY KEY(memory_id,space_id)
);
CREATE INDEX IF NOT EXISTS memory_vectors_space_memory ON memory_vectors(space_id,memory_id);`

const memorySupportsDDL = `CREATE TABLE IF NOT EXISTS memory_supports (
 memory_id TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 value TEXT NOT NULL
);`

// EnsureMemoryStorageSchema preserves initializeMemoryStorage's boundary: base
// tables are initialized first, then supports and the learned-lineage migration
// are savepoint-atomic. Catching a migration error retains the base tables in the
// enclosing transaction; rolling back the outer session removes all its writes.
// This is an owned live-transaction capability, not an autocommit initializer.
func (s *WriteSession) EnsureMemoryStorageSchema() error {
	if err := s.AssertReady(); err != nil {
		return err
	}
	if err := s.schema(memoryStorageDDL); err != nil {
		return err
	}
	return s.WithSavepoint(func(child *WriteSession) error {
		if err := child.schema(memorySupportsDDL); err != nil {
			return err
		}
		_, err := child.Exec(`UPDATE memories SET value=json_set(value,'$.lineageStatus','unverified')
 WHERE json_extract(value,'$.origin')='learned'
 AND json_extract(value,'$.lineageStatus') IS NULL`)
		return err
	})
}
