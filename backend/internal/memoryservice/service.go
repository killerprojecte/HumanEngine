// Package memoryservice composes authoritative refresh, listing and returned-body
// capture. It does not expose a bot/model facade or replace notification owners.
package memoryservice

import (
	"context"
	"errors"
	"math"
	"reflect"

	"github.com/killerprojecte/HumanEngine/backend/internal/assertionauthority"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertionlifecycle"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/commitments"
	"github.com/killerprojecte/HumanEngine/backend/internal/knowledge"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryread"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryworkspace"
	"github.com/killerprojecte/HumanEngine/backend/internal/projections"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/relationstorage"
	"github.com/killerprojecte/HumanEngine/backend/internal/semantic"
	"github.com/killerprojecte/HumanEngine/backend/internal/workingset"
)

type Object = assertions.Object
type Context struct {
	SceneID    string
	Simulation bool
}
type Reference struct {
	ID            string `json:"id"`
	Version       int64  `json:"version"`
	DeletionEpoch int64  `json:"deletionEpoch"`
}

// Notifications is deliberately mandatory. An adapter must enqueue exact-ref
// semantic notifications with source post-stack requalification, not invoke a
// model here. Until semantic authority/episode discovery/scheduler composition
// exists, this is an explicit incomplete production boundary, never a default.
type Notifications interface{ AssertionCommitted(string, Reference) error }
type Dependencies struct {
	Assertions    *assertions.Store
	ReadPublisher *recovery.ReadPublisher
	Commitments   *commitments.Store
	Relations     *relationstorage.Store
	Projections   *projections.Coordinator
	WorkingSet    *workingset.Service
	Knowledge     *knowledge.Service
	Semantic      *semantic.Store
	Notifications Notifications
	// Dirty must notify the existing workspace maintenance scheduler, not run it
	// within the current write child. No startup enumeration or polling is added.
	Dirty func()
	// DirtyInSession preserves synchronous readiness checks in the active writer.
	DirtyInSession func(*recovery.WriteSession)
	// Log is the actual runtime logging adapter. Projection failure after a
	// successful commit is diagnostic only; never return it as a write failure.
	Log                func(level, category, message string)
	CommitmentsEnabled func(commitments.Context) (bool, error)
	Authority          assertionauthority.Options
	Reranker           RerankerPort
}

// RerankerPort scores already-authorized, sanitized candidate texts strictly
// outside any SQLite read snapshot or authority lock.
type RerankerPort interface {
	Score(ctx context.Context, query string, documents []string) (scores []float64, weight float64, enabled bool, err error)
}
type Service struct {
	d                Dependencies
	revisions        *assertions.Coordinator
	publishedStore   *assertions.Store
	publish          func(context.Context, func(*assertions.Reader) ([]byte, error), func([]byte) error) error
	publishPrepared  func(context.Context, func(*assertions.Reader) ([]byte, error), func([]byte) error) error
	publishWorkspace func(context.Context, func(*workingset.Service) ([]byte, error), func([]byte) error) error
	readCurrentPlans func(context.Context, func(*commitments.ReadService) error) error
}

func New(d Dependencies) (*Service, error) {
	if d.Assertions == nil || d.Commitments == nil || d.Relations == nil || d.Projections == nil || d.WorkingSet == nil || d.Knowledge == nil || d.Semantic == nil || d.Notifications == nil || d.Dirty == nil || d.Log == nil || d.CommitmentsEnabled == nil || d.Authority.DateParser == nil || d.Authority.Compare == nil {
		return nil, errors.New("memory_service_dependencies_required")
	}
	s := &Service{d: d}
	if d.ReadPublisher != nil {
		var err error
		s.publish, err = d.Assertions.BindPublishedRead(d.ReadPublisher)
		if err != nil {
			return nil, err
		}
		s.publishPrepared, err = d.Assertions.BindPreparedRead(d.ReadPublisher)
		if err != nil {
			return nil, err
		}
		s.publishWorkspace, err = d.WorkingSet.BindPublishedRead(d.ReadPublisher)
		if err != nil {
			return nil, err
		}
		// Workspace candidate qualification is pure and can be refreshed before
		// a separately fenced response. Do not hold the writer reservation
		// during the optimistic read of its proofs, names or plan data.
		plans, err := d.Commitments.BindPreparedCurrent(d.ReadPublisher, d.Assertions, d.Authority)
		if err != nil {
			return nil, err
		}
		s.readCurrentPlans = func(ctx context.Context, read func(*commitments.ReadService) error) error {
			return plans(ctx, func(_ *assertions.Reader, c commitments.Context) (bool, error) {
				return d.CommitmentsEnabled(c)
			}, func(_ *assertions.Reader, r *commitments.ReadService, _ commitments.PublicationQuery) ([]byte, error) {
				return nil, read(r)
			}, func([]byte) error { return nil })
		}
		s.publishedStore = d.Assertions
	}
	c, e := assertions.NewCoordinator(d.Assertions, assertions.CoordinatorOptions{
		HistorySupports: s.historySupports, Retain: s.retain,
		RemoveProjection: func(st *assertions.Store, id string) error {
			if e := d.Projections.RemoveFrom(st, id); e != nil {
				return e
			}
			return s.unavailable(st, id)
		},
		Committed: s.committed,
		AfterCommit: func() error {
			if _, e := d.Projections.Flush(context.Background()); e != nil {
				d.Log("warn", "memory", "memory_projection_refresh_failed")
			}
			return nil
		},
	})
	if e != nil {
		return nil, e
	}
	s.revisions = c
	return s, nil
}
func value(o *Object, k string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(k)
	return v
}
func text(o *Object, k string) string { v, _ := value(o, k).(string); return v }
func object(v any) *Object            { o, _ := v.(*Object); return o }
func (s *Service) historySupports(st *assertions.Store, id string) (out []any, err error) {
	err = st.Read(context.Background(), func(r *assertions.Reader) error {
		a, e := assertionauthority.New(r, s.d.Authority)
		if e != nil {
			return e
		}
		out, e = a.HistorySupports(id)
		return e
	})
	return
}

// Retention is deliberately historical: it does not use current validity or
// domainSourceCurrent, which would erase history on source edits/expiry.
func (s *Service) retain(st *assertions.Store, record *Object) (ok bool, err error) {
	if text(record, "status") == "invalidated" || text(record, "lineageStatus") == "quarantined" {
		return false, nil
	}
	err = st.Read(context.Background(), func(r *assertions.Reader) error {
		sources, valid := value(record, "sources").([]any)
		if !valid {
			return errors.New("assertion_array_required")
		}
		for _, v := range sources {
			source := object(v)
			recalled, e := r.Recalled(text(source, "sceneId"), text(source, "messageId"))
			if e != nil {
				return e
			}
			if recalled {
				return nil
			}
		}
		ok = true
		return nil
	})
	return
}
func (s *Service) mutations(ws *recovery.WriteSession) *workingset.MutationHooks {
	return s.d.WorkingSet.WithSession(ws).Mutations(workingset.MutationPorts{ResolveCommitted: s.resolveCommitted})
}
func (s *Service) resolveCommitted(ws *recovery.WriteSession, c workingset.Context, refs []workingset.Reference) (out []workingset.Snapshot, err error) {
	err = s.d.Commitments.WithSession(ws).ReadCurrent(context.Background(), s.d.Assertions.WithSession(ws), s.d.CommitmentsEnabled, s.d.Authority, func(read *commitments.ReadService) error {
		resolver, e := memoryworkspace.NewResolver(read, s.d.Authority.DateParser)
		if e != nil {
			return e
		}
		out, e = resolver.Resolve(c, refs)
		return e
	})
	return
}

// ResolveWorkingSet is the actual concrete readonly/write scope adapter used
// when constructing workingset.Service. It never reenters a publication.
func workingSetResolver(ctx context.Context, plans *commitments.Store, assertionsStore *assertions.Store, enabled func(commitments.Context) (bool, error), options assertionauthority.Options, scope *workingset.Scope, c workingset.Context, refs []workingset.Reference, call func(*memoryworkspace.Resolver) error) error {
	return plans.ReadWorkingSetCurrent(ctx, scope, assertionsStore, enabled, options, func(read *commitments.ReadService) error {
		resolver, err := memoryworkspace.NewResolver(read, options.DateParser)
		if err != nil {
			return err
		}
		if !c.Simulation && scope.PinnedReadSession() != nil && len(refs) <= 40 {
			ids := make([]string, 0, len(refs))
			for _, ref := range refs {
				if ref.Kind == "assertion" {
					ids = append(ids, ref.ID)
				}
			}
			read.PrimeWorkspaceAssertions(ids)
		}
		return call(resolver)
	})
}
func ResolveWorkingSet(plans *commitments.Store, assertionsStore *assertions.Store, enabled func(commitments.Context) (bool, error), options assertionauthority.Options) func(*workingset.Scope, workingset.Context, []workingset.Reference) ([]workingset.Snapshot, error) {
	return func(scope *workingset.Scope, c workingset.Context, refs []workingset.Reference) (out []workingset.Snapshot, err error) {
		err = workingSetResolver(context.Background(), plans, assertionsStore, enabled, options, scope, c, refs, func(resolver *memoryworkspace.Resolver) error {
			var err error
			out, err = resolver.Resolve(c, refs)
			return err
		})
		return
	}
}
func ResolveWorkingSetView(plans *commitments.Store, assertionsStore *assertions.Store, enabled func(commitments.Context) (bool, error), options assertionauthority.Options) func(*workingset.Scope, workingset.Context, []workingset.Reference) (workingset.ViewResolution, error) {
	return func(scope *workingset.Scope, c workingset.Context, refs []workingset.Reference) (out workingset.ViewResolution, err error) {
		err = workingSetResolver(context.Background(), plans, assertionsStore, enabled, options, scope, c, refs, func(resolver *memoryworkspace.Resolver) error {
			var err error
			out, err = resolver.ResolveView(c, refs)
			return err
		})
		return
	}
}

func (s *Service) unavailable(st *assertions.Store, id string) error {
	return st.WithWriteSession(func(ws *recovery.WriteSession) error { _, e := s.mutations(ws).InvalidateAssertion(id); return e })
}
func (s *Service) purgeRelations(st *assertions.Store, id string) error {
	return st.WithWriteSession(func(ws *recovery.WriteSession) error {
		_, e := s.d.Relations.WithSession(ws).PurgeAssertion(id)
		return e
	})
}
func (s *Service) committed(st *assertions.Store, id string, version, epoch int64) error {
	if e := s.purgeRelations(st, id); e != nil {
		return e
	}
	if e := s.d.Projections.CommittedFrom(st, id, version, epoch); e != nil {
		return e
	}
	var record *Object
	if e := st.Read(context.Background(), func(r *assertions.Reader) error { var e error; record, e = r.Record(id); return e }); e != nil {
		return e
	}
	scope := object(value(record, "scope"))
	if text(scope, "kind") != "scene" {
		return nil
	}
	scene := text(scope, "sceneId")
	if e := st.WithWriteSession(func(ws *recovery.WriteSession) error {
		result, e := s.mutations(ws).Committed(workingset.Context{SceneID: scene}, []workingset.Reference{{Kind: "assertion", ID: id, Version: float64(version), DeletionEpoch: float64(epoch)}})
		if e == nil && result.Queued > 0 {
			s.notifyDirty(ws)
		}
		return e
	}); e != nil {
		return e
	}
	if scoped, ok := s.d.Notifications.(interface {
		AssertionCommittedInSession(*recovery.WriteSession, string, Reference) error
	}); ok {
		return st.WithWriteSession(func(ws *recovery.WriteSession) error {
			return scoped.AssertionCommittedInSession(ws, scene, Reference{id, version, epoch})
		})
	}
	return s.d.Notifications.AssertionCommitted(scene, Reference{id, version, epoch})
}
func (s *Service) owners() assertionlifecycle.Owners {
	return assertionlifecycle.Owners{
		RemoveProjection: func(st *assertions.Store, id string) error {
			if e := s.purgeRelations(st, id); e != nil {
				return e
			}
			if e := s.d.Projections.RemoveFrom(st, id); e != nil {
				return e
			}
			return s.unavailable(st, id)
		},
		BeforePurgeHistory: func(st *assertions.Store, id string) error {
			if e := s.purgeRelations(st, id); e != nil {
				return e
			}
			return s.unavailable(st, id)
		},
		BeforeInvalidateRecord: func(st *assertions.Store, id string) error {
			if e := s.d.Knowledge.PurgeInAssertionScope(st, id); e != nil {
				return e
			}
			return st.WithWriteSession(func(ws *recovery.WriteSession) error { return s.d.Semantic.WithSession(ws).PurgeAssertion(id) })
		},
	}
}
func (s *Service) refresh(tx *assertions.RevisionTxn) error {
	p, e := assertionlifecycle.New(tx, s.owners(), s.d.Authority)
	if e != nil {
		return e
	}
	_, e = p.RefreshSupport()
	return e
}
func (s *Service) RefreshSupport(ctx context.Context) error {
	if s.d.Assertions == s.publishedStore {
		var stale bool
		err := s.readAssertions(ctx, s.d.Assertions, func(r *assertions.Reader) error {
			rows, err := assertionlifecycle.Unsupported(r, s.d.Authority)
			stale = len(rows) != 0
			return err
		})
		if err != nil || !stale {
			return err
		}
	}
	return s.revisions.Transaction(ctx, s.refresh)
}

// Session copies must see their uncommitted changes, never a different WAL
// snapshot. Only the installation's original store uses the read pool.
func (s *Service) readAssertions(ctx context.Context, st *assertions.Store, read func(*assertions.Reader) error) error {
	if st != s.publishedStore {
		return st.Read(ctx, read)
	}
	return s.publish(ctx, func(r *assertions.Reader) ([]byte, error) {
		return nil, read(r)
	}, func([]byte) error { return nil })
}

func ready(ctx context.Context, st *assertions.Store) error {
	return st.Read(ctx, func(r *assertions.Reader) error { return r.AssertReady() })
}
func (s *Service) read(ctx context.Context, st *assertions.Store, input memoryread.Input) (out []*Object, err error) {
	err = s.readAssertions(ctx, st, func(r *assertions.Reader) error {
		read, e := memoryread.New(r, s.d.Authority)
		if e != nil {
			return e
		}
		out, e = read.List(input)
		return e
	})
	if err != nil {
		return nil, err
	}
	return
}
func (s *Service) List(ctx context.Context, c Context, person string) ([]*Object, error) {
	return s.list(ctx, c, memoryread.Input{SceneID: c.SceneID, Simulation: c.Simulation, PersonID: person})
}
func (s *Service) ListByIDs(ctx context.Context, c Context, ids []string) ([]*Object, error) {
	return s.list(ctx, c, memoryread.Input{SceneID: c.SceneID, Simulation: c.Simulation, IDs: append([]string{}, ids...)})
}

// CurrentModelSourceRecord revalidates one already prepared identifier-only
// receipt. The read checks scope, applicability and live proofs without running
// a second global support refresh or registering content exposure.
func (s *Service) CurrentModelSourceRecord(ctx context.Context, c Context, id string) (*Object, error) {
	rows, err := s.read(ctx, s.d.Assertions, memoryread.Input{SceneID: c.SceneID, Simulation: c.Simulation, IDs: []string{id}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

func (s *Service) list(ctx context.Context, c Context, input memoryread.Input) ([]*Object, error) {
	if e := s.readAssertions(ctx, s.d.Assertions, func(r *assertions.Reader) error { return r.AssertReady() }); e != nil {
		return nil, e
	}
	if !c.Simulation {
		if e := s.RefreshSupport(ctx); e != nil {
			return nil, e
		}
	}
	return s.read(ctx, s.d.Assertions, input)
}
func (s *Service) CaptureParentReferences(ctx context.Context, c Context, returned []*Object) ([]Reference, error) {
	if c.Simulation {
		return []Reference{}, nil
	}
	if len(returned) > 40 {
		return nil, errors.New("workspace_candidate_limit")
	}
	return s.capture(ctx, c, returned, true)
}
func (s *Service) CaptureExposedReferences(ctx context.Context, c Context, returned []*Object) ([]Reference, error) {
	if c.Simulation {
		return []Reference{}, nil
	}
	return s.capture(ctx, c, returned, true)
}
func (s *Service) capture(ctx context.Context, c Context, returned []*Object, refresh bool) ([]Reference, error) {
	if s.d.Assertions == s.publishedStore {
		if refresh {
			if err := s.RefreshSupport(ctx); err != nil {
				return nil, err
			}
		}
		if len(returned) == 0 {
			return []Reference{}, nil
		}
		out := []Reference{}
		var legacy bool
		capture := func(r *assertions.Reader) error {
			var err error
			out, legacy, err = s.captureCurrent(r, c.SceneID, returned, nil)
			return err
		}
		var err error
		if refresh {
			err = s.readAssertions(ctx, s.d.Assertions, capture)
		} else {
			err = s.publishPrepared(ctx, func(r *assertions.Reader) ([]byte, error) {
				return nil, capture(r)
			}, func([]byte) error { return nil })
		}
		if err != nil || !legacy {
			return out, err
		}
	}
	out := []Reference{}
	err := s.revisions.Transaction(ctx, func(tx *assertions.RevisionTxn) error {
		// Recheck a legacy import inside the real writer, after any intervening
		// recall or revision. The read-only probe never authorizes a write.
		if e := ready(ctx, tx.Store); e != nil {
			return e
		}
		if refresh {
			if e := tx.Transaction(ctx, s.refresh); e != nil {
				return e
			}
		}
		// Administrative capture imports only its selected, requalified
		// legacy rows. Unrelated support maintenance never runs under
		// this GET's writer lock.
		return tx.Store.Read(ctx, func(r *assertions.Reader) error {
			var err error
			out, _, err = s.captureCurrent(r, c.SceneID, returned, tx.Store.ImportLegacy)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) captureCurrent(r *assertions.Reader, scene string, returned []*Object, importLegacy func(*Object, []any) (assertions.State, error)) ([]Reference, bool, error) {
	ids := make([]string, len(returned))
	for i, record := range returned {
		if record == nil {
			return nil, false, errors.New("memory_record_required")
		}
		ids[i] = text(record, "id")
	}
	read, err := memoryread.New(r, s.d.Authority)
	if err != nil {
		return nil, false, err
	}
	records, err := read.List(memoryread.Input{SceneID: scene, IDs: ids})
	if err != nil {
		return nil, false, err
	}
	current := make(map[string]*Object, len(records))
	for _, record := range records {
		current[text(record, "id")] = record
	}
	out := []Reference{}
	for _, record := range returned {
		body := record.Clone()
		body.Delete("score")
		id := text(record, "id")
		authorized := current[id]
		if authorized == nil || !deepEqual(authorized, body) {
			continue
		}
		state, err := r.State(id)
		if err != nil {
			return nil, false, err
		}
		if state.Deleted {
			continue
		}
		if state.Version == 0 && state.DeletionEpoch == 0 {
			if importLegacy == nil {
				return nil, true, nil
			}
			authority, err := assertionauthority.New(r, s.d.Authority)
			if err != nil {
				return nil, false, err
			}
			proofs, err := authority.HistorySupports(id)
			if err != nil {
				return nil, false, err
			}
			if _, err = importLegacy(authorized, proofs); err != nil {
				return nil, false, err
			}
			state, err = r.State(id)
			if err != nil {
				return nil, false, err
			}
		}
		if state.Version > 0 {
			out = append(out, Reference{id, state.Version, state.DeletionEpoch})
		}
	}
	return out, false, nil
}

// Node isDeepStrictEqual on the JSON-shaped record domain ignores object key
// insertion order, preserves array order/property presence, and uses Object.is
// for numbers (NaN equals NaN, negative zero differs). JSON text is not equality.
func deepEqual(a, b any) bool {
	switch x := a.(type) {
	case *Object:
		y, ok := b.(*Object)
		if !ok {
			return false
		}
		if x == nil || y == nil {
			return x == y
		}
		if x.Len() != y.Len() {
			return false
		}
		for _, m := range x.Members() {
			v, present := y.Get(m.Key)
			if !present || !deepEqual(m.Value, v) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i, v := range x {
			if !deepEqual(v, y[i]) {
				return false
			}
		}
		return true
	case float64:
		y, ok := b.(float64)
		return ok && ((math.IsNaN(x) && math.IsNaN(y)) || x == y && (x != 0 || math.Signbit(x) == math.Signbit(y)))
	default:
		return reflect.DeepEqual(a, b)
	}
}

func (s *Service) notifyDirty(session *recovery.WriteSession) {
	if s.d.DirtyInSession != nil {
		s.d.DirtyInSession(session)
	} else {
		s.d.Dirty()
	}
}
