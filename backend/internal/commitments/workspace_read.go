package commitments

import "unicode/utf8"

// PrimeWorkspaceAssertions prefetches raw proof, recall and source inputs in
// this pinned view only. The ordinary read path still validates every ref.
// Noncanonical SQLite text bindings need the original individual lookup.
func (s *ReadService) PrimeWorkspaceAssertions(ids []string) {
	if s.primeInputs == nil || len(ids) < 2 || len(ids) > 40 || s.check() != nil {
		return
	}
	for _, id := range ids {
		if !utf8.ValidString(id) {
			return
		}
	}
	s.primeInputs(ids)
}

// Workspace methods retain the exact ReadCurrent callback lifetime. These are
// narrow real owners, not arbitrary query or substitute authorization ports.
func (s *ReadService) AssertReady() error {
	if e := s.check(); e != nil {
		return e
	}
	return s.reader.ready()
}
func (s *ReadService) CurrentAssertion(ctx Context, ref Reference) (*Assertion, error) {
	if e := s.check(); e != nil {
		return nil, e
	}
	return s.current(ctx, ref)
}
func (s *ReadService) SourceHead(scene, message string) (*Object, error) {
	if e := s.check(); e != nil {
		return nil, e
	}
	return s.sourceHead(scene, message)
}
func (s *ReadService) Heads(scene string) ([]any, error) {
	if e := s.check(); e != nil {
		return nil, e
	}
	return s.reader.Heads(scene)
}
func (s *ReadService) Enabled(ctx Context) (bool, error) {
	if e := s.check(); e != nil {
		return false, e
	}
	return s.enabled(ctx)
}
