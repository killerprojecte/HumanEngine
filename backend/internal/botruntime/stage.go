package botruntime

import (
	"context"
	"github.com/killerprojecte/HumanEngine/backend/internal/dispatch"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/replyplan"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
	"sync"
	"time"
)

type stage struct {
	context.Context
	signal       *dispatch.Signal
	cancel       context.CancelCauseFunc
	mu           sync.Mutex
	timer        modelservice.Timer
	stop         func() bool
	closed       bool
	hardDeadline bool
}

func (r *Runtime) newStage(t *turn, role string) *stage {
	ms := t.settings.PlannerTimeoutMS
	if role == "replyer" {
		ms = t.settings.ReplyerTimeoutMS
	}
	s := r.newPhase(t, ms, false)
	t.context.stage.Store(s)
	return s
}

// A completed draft owns independent review/hook/transport phases. These do not
// replace generation's context, and streaming progress cannot extend their budget.
func (r *Runtime) newPhase(t *turn, ms float64, hard bool) *stage {
	ctx, cancel := context.WithCancelCause(context.Background())
	if t.proactive {
		ctx, _ = scheduler.WithModelPriority(ctx, 2)
	}
	s := &stage{Context: ctx, cancel: cancel, signal: dispatch.NewSignal(), hardDeadline: hard}
	s.stop = context.AfterFunc(t.context.root, func() { s.abort(code("context_cancelled")) })
	var timeout error = code("model_stage_timeout")
	if hard {
		timeout = context.DeadlineExceeded
	}
	s.mu.Lock()
	s.timer = r.services.Clock.AfterFunc(ms, func() { s.abort(timeout) })
	s.mu.Unlock()
	if t.context.root.Aborted() {
		s.abort(code("context_cancelled"))
	}
	return s
}
func (s *stage) abort(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.cancel(err)
	s.mu.Unlock()
	s.signal.Abort(err)
}
func (s *stage) progress() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hardDeadline {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}
func (s *stage) close() {
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	s.stop()
}
func (r *Runtime) eligible(c *TurnContext) (bool, error) { return r.eligibleSignal(c, c.Signal()) }
func (r *Runtime) eligibleSignal(c *TurnContext, signal *dispatch.Signal) (bool, error) {
	// Only the source recovery readiness probe deliberately becomes false.
	if r.services.Authority.Ready() != nil {
		return false, nil
	}
	if c.root.Aborted() || signal.Aborted() || r.closed.Load() {
		return false, nil
	}
	s := r.state(c.Scene.ID)
	if s != c.owner.state || s.closed.Load() {
		return false, nil
	}
	v := s.view.Load()
	if c.Mode != "simulation" {
		enabled, err := r.services.Authority.SceneParticipationEnabled(v.scene)
		if err != nil || !enabled {
			return false, err
		}
	}
	c.mu.Lock()
	checks := append([]func(ReadAuthority) (bool, error){}, c.validations...)
	c.mu.Unlock()
	for _, check := range checks {
		if valid, err := check(r.services.Authority); err != nil || !valid {
			return valid, err
		}
	}
	// Source dependencies are copied after validations, which may add dependencies
	// or abort the turn. Re-read the local recall view for the same reason.
	if c.root.Aborted() || signal.Aborted() {
		return false, nil
	}
	c.mu.Lock()
	deps := append([]string{}, c.dependencyOrder...)
	c.mu.Unlock()
	v = s.view.Load()
	for _, id := range deps {
		if v.recalled[id] {
			return false, nil
		}
	}
	if len(deps) == 0 {
		return true, nil
	}
	return r.services.Authority.ValidateSources(v.scene, nil, deps)
}
func (r *Runtime) completion(t *turn, s *stage, role, stageName string, messages, tools []*Object) (Completion, error) {
	r.trace(Event{SceneID: t.context.Scene.ID, TurnID: t.context.TurnID, Stage: stageName, Status: "started"})
	start := time.Now()
	result, err := trackedWithin(r, s, func(settle func(Completion, error)) {
		r.services.Models.Start(s, ModelRequest{role, stageName, messages, tools, t.context, s.progress}, settle)
	})
	t.recordCompletion(stageName, time.Since(start), result, err, tools)
	return result, err
}

func (t *turn) recordCompletion(stageName string, duration time.Duration, result Completion, err error, tools []*Object) {
	if t.replyTrace == nil {
		return
	}
	step := replytrace.Step{Stage: stageName, Status: "completed", ModelID: result.ModelID, DurationMS: duration.Milliseconds()}
	if err != nil {
		step.Status = "failed"
	}
	for _, call := range result.ToolCalls {
		// Do not archive arbitrary tool names invented by the model.
		if toolNamed(tools, call.Name) != nil {
			step.Tools = append(step.Tools, call.Name)
		}
	}
	t.appendReplyStep(step)
}

func (t *turn) recordTool(event Event) {
	if t.replyTrace == nil {
		return
	}
	var results *int
	if count, ok := event.Counts["results"]; ok {
		results = &count
	}
	t.appendReplyStep(replytrace.Step{
		Stage: "tool", Status: event.Status, Reason: event.Reason,
		Tools: []string{event.ToolName}, Results: results,
	})
}

func (t *turn) appendReplyStep(step replytrace.Step) {
	t.context.mu.Lock()
	defer t.context.mu.Unlock()
	if !t.replyTraceClosed {
		t.replyTrace.Steps = append(t.replyTrace.Steps, step)
	}
}

func (r *Runtime) executeTool(t *turn, ctx context.Context, name string, args any) (any, error) {
	if name == "messages.search" {
		return r.searchMessages(t, args)
	}
	if replyplan.IsMessageReadTool(name) {
		return r.read(t, ctx, name, args)
	}
	return r.executeExtensionTool(t, ctx, name, args, "")
}
func (r *Runtime) executeExtensionTool(t *turn, ctx context.Context, name string, args any, requiredEffect string) (any, error) {
	for _, e := range r.exts() {
		for _, tool := range extensionTools(e, t.context) {
			if get(tool, "name") == name && (requiredEffect == "" || get(tool, "effect") == requiredEffect) {
				if e.Execute == nil {
					return nil, code("tool_unavailable")
				}
				return trackedWithin(r, ctx, func(settle func(any, error)) { e.Execute(ctx, name, args, t.context, settle) })
			}
		}
	}
	if requiredEffect == "send" {
		return nil, code("dialogue_forbidden_tool")
	}
	return nil, code("tool_unavailable")
}
func (r *Runtime) promptAuthority(t *turn, tools []*Object) (any, error) {
	return r.promptAuthorityUsing(t, r.services.Authority)
}
func (r *Runtime) promptAuthorityUsing(t *turn, authority ReadAuthority) (any, error) {
	current := []*Object{}
	for _, e := range r.exts() {
		current = append(current, extensionTools(e, t.context)...)
	}
	return authority.PromptAuthority(t.context.Scene, current)
}
