package learningbatch

import (
	"context"
	"errors"
	"fmt"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelread"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
	"github.com/killerprojecte/HumanEngine/backend/internal/sourceadmission"
)

type call struct {
	Name      string
	Arguments *Object
}
type batch struct {
	r            *Runner
	ctx          context.Context
	scene        string
	messages     []*Object
	settings     Settings
	projection   *replyplan.ContextProjection
	ticket       *modelread.Ticket
	evidence     []any
	localTarget  *memoryservice.LocalCorrection
	localStopped bool
}

func (b *batch) assert() error {
	if b.ticket != nil {
		// Permission revision is independent of cancellation. Source assert() is
		// synchronous: a cancelled provider context is not itself a revoked ticket.
		return b.r.d.Policy.Assert(context.WithoutCancel(b.ctx), b.ticket)
	}
	return nil
}
func (b *batch) prompt(key string) string {
	prefix := b.r.schemas.prompts[key]
	for _, m := range b.messages {
		if get(m, "learningContextOnly") == true {
			prefix += "\nMessages with learningContextOnly=true may clarify another source but cannot establish a durable memory or habit by themselves. "
			break
		}
	}
	return prefix + b.subjectPrompt()
}
func (b *batch) subjectPrompt() string {
	return b.r.schemas.prompts[fmt.Sprintf("instructions%d", mode(b.settings))]
}
func (b *batch) now() string { return b.r.d.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func (b *batch) complete(system string, payload *Object, tools []map[string]any, supplemental bool) ([]call, error) {
	if e := b.assert(); e != nil {
		return nil, e
	}
	text, e := b.projection.Stringify(payload)
	if e != nil {
		return nil, e
	}
	ctx := modelservice.WithDiagnosticScope(b.ctx, modelservice.DiagnosticScope{Stage: "learning", SceneID: b.scene})
	ctx = providertransport.WithModelReadGuard(ctx, func(ctx context.Context) error {
		if b.ticket != nil {
			return b.r.d.Policy.Assert(context.WithoutCancel(ctx), b.ticket)
		}
		return nil
	})
	if supplemental {
		ctx, _ = scheduler.WithModelPriority(scheduler.WithoutOverdueLearning(ctx), 2)
		ctx = providertransport.WithMaintenanceBudget(ctx)
	}
	response, e := b.r.d.Models.Complete(ctx, providertransport.CompletionRequest{Role: "learning", SingleAttempt: supplemental, Messages: []*providertransport.Message{{Visible: map[string]any{"role": "system", "content": system}}, {Visible: map[string]any{"role": "user", "content": text}}}, Tools: tools})
	if e != nil {
		return nil, e
	}
	if response.Assistant != nil {
		defer response.Assistant.Release()
	}
	if e = b.assert(); e != nil {
		return nil, e
	}
	out := []call{}
	for _, raw := range response.ToolCalls {
		v, err := toObject(raw)
		if err != nil {
			return nil, err
		}
		a, _ := get(v, "arguments").(*Object)
		name := str(get(v, "name"))
		if supplemental {
			if name != "learning.judgment" {
				continue
			}
			// Unpack before restoring model-facing IDs so a bad reference
			// affects only its own decision, not valid siblings in this call.
			props := tools[0]["inputSchema"].(map[string]any)["properties"].(map[string]any)
			for _, group := range []struct{ field, tool string }{
				{"reconciliations", "learning.reconcile"}, {"repairs", "learning.repair"}, {"reviews", "learning.review_empty"},
			} {
				_, ok := props[group.field]
				if !ok {
					continue
				}
				items := arr(get(a, group.field))
				for _, item := range items[:min(len(items), 8)] {
					args, _ := item.(*Object)
					c, err := b.restoreCall(group.tool, args)
					if err != nil {
						return nil, err
					}
					out = append(out, c)
				}
			}
			// There is exactly one result envelope. No follow-up or replay.
			return out, nil
		}
		c, err := b.restoreCall(name, a)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (b *batch) restoreCall(name string, a *Object) (call, error) {
	if a == nil {
		a = new(Object)
	} else {
		a = a.Clone()
	}
	if name == "learning.propose" || name == "learning.review_empty" {
		a.Delete("mergeIntoId")
		a.Delete("supersedesId")
	}
	restored, err := b.projection.RestoreArguments(a)
	if err != nil {
		if err.Error() != "context_reference_unknown" && err.Error() != "context_reference_cross_scene" {
			return call{}, err
		}
		b.r.log("warn", err.Error())
		return call{name, obj("invalidReference", true)}, nil
	}
	a, _ = restored.(*Object)
	return call{name, a}, nil
}

func tool(name, description string, schema map[string]any) map[string]any {
	return map[string]any{"name": name, "description": description, "inputSchema": schema}
}
func (r *Runner) Run(ctx context.Context, scene string, messages []*Object, progress *Progress) (bool, error) {
	if progress == nil {
		return false, errors.New("learning_progress_required")
	}
	s, e := r.d.Reads.Settings(ctx)
	if e != nil {
		return false, e
	}
	b := &batch{r: r, ctx: ctx, scene: scene, messages: messages, settings: s, projection: replyplan.NewContextProjection(scene)}
	allowed, e := r.d.Policy.PersonalizationAllowed(ctx, scene)
	if e != nil {
		return false, e
	}
	if allowed {
		b.ticket, e = r.d.Policy.Require(ctx, scene)
		if e != nil {
			return false, e
		}
	}
	b.evidence, e = sourceadmission.TrustedEvidence(messages, func(sc, id string) (bool, error) { return r.d.Reads.Recalled(ctx, sc, id) })
	if e != nil {
		return false, e
	}
	if e = b.assert(); e != nil {
		return false, e
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	residual, e := b.captureLocally(progress)
	if e != nil {
		return false, e
	}
	if len(residual) == 0 {
		if e = b.assert(); e != nil {
			return false, e
		}
		return !b.localStopped && ctx.Err() == nil, ctx.Err()
	}
	b.messages = residual
	exposed := make(map[string]bool, len(residual))
	for _, m := range residual {
		exposed[str(get(m, "id"))] = true
	}
	evidence := b.evidence[:0]
	for _, ev := range b.evidence {
		if exposed[str(get(ev, "messageId"))] {
			evidence = append(evidence, ev)
		}
	}
	b.evidence = evidence
	calls, e := b.extract()
	if e != nil {
		return false, e
	}
	calls, e = b.adjudicate(calls)
	if e != nil {
		return false, e
	}
	calls = consolidateBatchCalls(calls)
	if e = b.assert(); e != nil {
		return false, e
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	persisted, err := b.persist(calls, progress)
	return persisted && ctx.Err() == nil, err
}
