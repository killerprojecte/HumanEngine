package botruntime

import (
	"fmt"
	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/promptcache"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
)

// turnFrame contains only the current turn's handoff between native phases.
// Stages live through the complete pipeline, including later guarded effects.
type turnFrame struct {
	repeat                                   *dispatch.Segment
	proceed                                  bool
	stages                                   []*stage
	extensions                               []*Extension
	allTools                                 []*Object
	extensionTools                           []*Object
	authority                                any
	admitted                                 map[string]bool
	window                                   promptcache.Options
	participationKey                         string
	recent                                   []*Object
	manualContext                            string
	projection                               *replyplan.ContextProjection
	imageContext                             []any
	quoteCandidates                          []*Object
	learned                                  []any
	extensionDependencies                    []string
	decision                                 *Object
	targets                                  []string
	replyerRecent                            []*Object
	plannerKey                               string
	plannerRole                              string
	grounding                                *Grounding
	plan                                     *Object
	deliveries                               []*Object
	packedText                               string
	replyerStableRows                        *int
	participationCompacted, plannerCompacted olderContext
	providerWebEvidence                      bool
	fastRedBag                               bool
	redBagClaimed                            bool
	skipPlan                                 bool
	preActionReceipts                        []*Object
	preClaimedRedBags                        map[string]bool
}

func (r *Runtime) execute(t *turn) {
	defer t.drainDone()
	var err error
	if t.context.Mode == "real" && r.observer.Load() != nil {
		t.replyTrace = &replytrace.Trace{SceneID: t.context.Scene.ID, TurnID: t.context.TurnID}
	}
	issues := 0
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("runtime_turn_panic: %v", cause)
		}
		if err != nil {
			t.result.Err = err
			t.result.Status = "failed"
			t.result.Reason = "turn_failed"
			if t.context.root.Aborted() {
				t.result.Status = "cancelled"
				t.result.Reason = "context_cancelled"
			} else if t.context.Mode == "real" {
				r.emitPluginEvent(obj("type", "runtime.error", "version", float64(1), "sceneId", t.context.Scene.ID, "turnId", t.context.TurnID, "code", "turn_failed"))
			}
		}
		r.finish(t, issues)
	}()
	err = r.pipeline(t, &issues)
}
func (r *Runtime) pipeline(t *turn, issues *int) error {
	if owner, ok := r.services.Models.(TurnModelOwner); ok {
		if err := owner.BeginTurn(t.context.root, t.context); err != nil {
			return err
		}
	}
	f := new(turnFrame)
	defer func() {
		for i := len(f.stages) - 1; i >= 0; i-- {
			f.stages[i].close()
		}
	}()
	for _, phase := range []func(*turn, *turnFrame, *int) error{r.prepareTurn, r.participateTurn, r.planTurn} {
		if f.skipPlan && phase != nil {
			f.skipPlan = false
			break
		}
		f.proceed = false
		if err := phase(t, f, issues); err != nil || !f.proceed {
			return err
		}
	}
	t.recordDecisions(f.decision, f.plan)
	if f.repeat != nil {
		_, err := r.send(t, t.context.root, obj("operationId", repeatDelivery, "segments", segmentsValue([]dispatch.Segment{*f.repeat})), true)
		return err
	}
	return r.replyTurn(t, f, issues)
}
