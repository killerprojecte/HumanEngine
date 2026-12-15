package recovery

import "errors"

// ErrSupportReadWindowChanged carries no authority. Its sole caller may use
// the strict original path, which must independently qualify the input again.
var ErrSupportReadWindowChanged = errors.New("recovery_support_read_window_changed")

type readyObservation struct {
	sidecar stamp
	audit   uint64
}
type supportReadObservation struct {
	sidecar       readyObservation
	gate          string
	changes, data int64
}

// WithStableSupportRead borrows the already-owned physical main transaction
// for one pure provenance analysis. Existing writer scopes are suspended and
// the native connection is read-only while the callback runs. The independent
// ledger is fully verified at both ends, not held for the duration. Inputs are
// tentative until the second witness has accepted the same snapshot. Do not
// publish, call a mutator, or retain read handles from this callback.
func (s *WriteSession) WithStableSupportRead(analyze func(*WorkingSetReadSession) error) (used bool, err error) {
	s.mu.Lock()
	if err = s.check(); err != nil {
		s.mu.Unlock()
		return false, err
	}
	// Bypassing capture would leave an incomplete witness for a separate
	// publication. Leave historical/custom observations on the old path.
	if s.readCapture != nil || len(s.rows) != 0 || len(s.statements) != 0 {
		s.mu.Unlock()
		return false, nil
	}
	if analyze == nil {
		s.mu.Unlock()
		return false, errors.New("recovery_support_analysis_required")
	}
	before, err := s.observeStableSupportRead()
	if err != nil {
		s.mu.Unlock()
		return false, err
	}
	s.current = nil
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		// The read projection has already expired every borrowed SQL handle.
		// Restore the original write authorizer before unsuspending the owner.
		restore := s.protect(0)
		s.current = s
		if restore != nil {
			s.fatal = errors.Join(s.fatal, restore)
		}
		err = errors.Join(err, restore, s.check())
		if err != nil {
			return
		}
		after, e := s.observeStableSupportRead()
		if e != nil {
			err = errors.Join(ErrSupportReadWindowChanged, e)
			return
		}
		if before != after {
			err = ErrSupportReadWindowChanged
		}
	}()
	project := workingSetReadProjection(s.ctx, func(read *WorkingSetReadSession) ([]byte, error) {
		return nil, analyze(read)
	})
	_, err = project(s.conn)
	return true, err
}

func (s *WriteSession) observeStableSupportRead() (seen supportReadObservation, err error) {
	if err = s.check(); err != nil {
		return
	}
	read := func(query string, dest ...any) error {
		return s.conn.QueryRowContext(s.ctx, query).Scan(dest...)
	}
	if err = read("SELECT value FROM main.recovery_gate WHERE id=1", &seen.gate); err != nil {
		return
	}
	var gate Gate
	gate, _, err = decodeGate(seen.gate)
	if err != nil {
		return
	}
	if gate.Authority != s.authority.path {
		return seen, errors.New("recovery_authority_not_bound")
	}
	if err = read("SELECT total_changes()", &seen.changes); err != nil {
		return
	}
	if err = read("PRAGMA main.data_version", &seen.data); err != nil {
		return
	}
	err = s.readySnapshot(gate, &seen.sidecar)
	return seen, err
}
