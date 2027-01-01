package learningowner

import (
	"context"
	"database/sql"
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/assertions"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
)

func (o *Owner) Search(ctx context.Context, scene, query string) ([]*Object, error) {
	return o.search(ctx, scene, query, false)
}

// SearchIndexed skips an already-completed lexical pass. It returns no
// results if a current semantic index cannot service this optional lookup.
func (o *Owner) SearchIndexed(ctx context.Context, scene, query string) ([]*Object, error) {
	return o.search(ctx, scene, query, true)
}

func (o *Owner) search(ctx context.Context, scene, query string, indexedOnly bool) (out []*Object, err error) {
	empty := []*Object{}
	if ctx.Err() != nil {
		return empty, nil
	}
	ticket, e := o.d.Read.Require(ctx, scene)
	if e != nil {
		return nil, e
	}
	guard := func() error { return o.d.Read.Assert(ctx, ticket) }
	lexical := func() ([]*Object, error) {
		if indexedOnly {
			return empty, nil
		}
		if e := guard(); e != nil {
			return nil, e
		}
		res, err := o.d.Memory.Search(o.readGuard(ctx, ticket), memoryservice.Context{SceneID: scene}, query, "", nil)
		if err != nil {
			return nil, err
		}
		if e := guard(); e != nil {
			return nil, e
		}
		return res, nil
	}
	state, e := o.indexState(ctx)
	if e != nil {
		o.log("warn", "query_embedding_unavailable")
		return lexical()
	}
	active := state.active
	if !indexUsable(state, active) {
		return lexical()
	}
	result, e := o.d.Models.Embeddings(o.readGuard(ctx, ticket), state.selected.model, []string{query})
	if e != nil {
		if e.Error() == "embedding_dimensions_mismatch" {
			_ = o.markIndexIncompatible(ctx, str(active, "generationId"))
		}
		if ctx.Err() != nil {
			return empty, nil
		}
		o.log("warn", "query_embedding_unavailable")
		return lexical()
	}
	if ctx.Err() != nil {
		return empty, nil
	}
	if e = guard(); e != nil {
		return nil, e
	}
	// Generation, model ticket and evidence all belong to one verified
	// read transaction. Never hold it across the network or upgrade it.
	incompatible := false
	err = o.d.Authority.PublishSnapshot(ctx, o.d.Main, o.d.ReadPublisher, func(conn *sql.Conn) ([]byte, error) {
		return nil, o.withAssertionReader(ctx, conn, func(r *assertions.Reader) error {
			if !o.d.Read.ValidInReader(ticket, r) {
				return errors.New("memory_read_revoked")
			}
			current, e := readIndexState(func(q string, a ...any) (indexRows, error) { return conn.QueryContext(ctx, q, a...) }, false)
			if e != nil {
				return e
			}
			var vector *memoryservice.SearchVector
			if indexUsable(current, active) {
				if len(result.Vectors) == 0 || get(active, "dimensions") != float64(len(result.Vectors[0])) {
					incompatible = true
					return nil
				}
				vector = &memoryservice.SearchVector{SpaceID: str(active, "spaceId"), Vector: result.Vectors[0]}
			}
			if indexedOnly && vector == nil {
				return nil
			}
			out, e = o.d.Memory.SearchOnSnapshot(r, memoryservice.Context{SceneID: scene}, query, "", vector)
			return e
		})
	}, func([]byte) error { return nil })
	if err == nil && incompatible {
		// markIndexIncompatible rechecks the active generation under writer.
		_ = o.markIndexIncompatible(ctx, str(active, "generationId"))
		return lexical()
	}
	if err != nil {
		if ctx.Err() != nil {
			return empty, nil
		}
		o.log("warn", "query_embedding_unavailable")
		return lexical()
	}
	if e = guard(); e != nil {
		return nil, e
	}
	if len(out) > 1 {
		out = o.d.Memory.RerankPublished(o.readGuard(ctx, ticket), memoryservice.Context{SceneID: scene}, query, out)
		if ctx.Err() != nil {
			return empty, nil
		}
		if e = guard(); e != nil {
			return nil, e
		}
	}
	return
}
