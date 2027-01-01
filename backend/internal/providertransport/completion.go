package providertransport

import (
	"context"
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
	"github.com/killerprojecte/HumanEngine/backend/internal/quiescence"
	"maps"
	"reflect"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
)

// Message owns native Responses continuation by exact object identity. Copying
// visible fields or copying this struct does not grant continuation ownership.
// V1 opaque continuations remain owned by the plugin host, not this struct.
type Message struct {
	continuation *plugins.ContinuationRef
	router       *NativeModels

	Visible map[string]any
	owner   *Message
	modelID string
	output  []any
}
type Completion struct {
	// PlainReplyText is set only by an opt-in model on an unforced, tool-free final reply.
	PlainReplyText string
	Text           string
	ToolCalls      []any
	Usage          map[string]any
	ModelID        string
	Assistant      *Message
	Summary        map[string]any
}
type CompletionRequest struct {
	FirstContent  func()
	Role          string
	NativeOnly    bool
	SingleAttempt bool // discretionary work: no retry or route fallback
	Messages      []*Message
	Tools         []map[string]any
}
type NativeModels struct {
	Router            RouterFactory
	routers           routerOwners
	Diagnostics       DiagnosticSink
	Calls             ModelCallSink
	Usage             ModelUsageSink
	requests          quiescence.Group
	attempts          quiescence.Group
	Host              *plugins.V1Host
	ProviderSnapshots map[string]map[string]any
	ModelSnapshots    map[string]map[string]any

	Policy     *modelservice.Policy
	Client     *Client
	Providers  map[string]Provider
	Prices     map[string]map[string]float64
	CacheModes map[string]string
}

func (m *NativeModels) Complete(ctx context.Context, request CompletionRequest) (*Completion, error) {
	doneWork, ok := m.requests.Start()
	if !ok {
		return nil, safe("native_models_closed")
	}
	defer doneWork()
	if ctx == nil {
		ctx = context.Background()
	}
	if e := checkModelRead(ctx); e != nil {
		return nil, e
	}
	if m.Router != nil {
		router, release, err := m.operationRouter(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		return router.Complete(ctx, request)
	}
	if m.Policy == nil || m.Client == nil {
		return nil, errors.New("native_provider_composition_required")
	}
	messages := make([]map[string]any, len(request.Messages))
	for i, msg := range request.Messages {
		if msg == nil {
			return nil, safe("invalid_provider_response")
		}
		messages[i] = msg.Visible
	}
	expanded, e := providerwire.ExpandContextMessages(messages)
	if e != nil {
		return nil, safe(e.Error())
	}
	names := make([]string, len(request.Tools))
	wireNames := map[string]string{}
	for i, tool := range request.Tools {
		name, ok := tool["name"].(string)
		if !ok {
			return nil, safe("invalid_tool_name")
		}
		names[i] = name
		wireNames[providerwire.WireName(name)] = name
	}
	hasImages := false
	for _, message := range expanded {
		if images, ok := message["images"].([]any); ok && len(images) > 0 {
			hasImages = true
		}
	}
	ctx, e = WithBudgetRequest(ctx)
	if e != nil {
		return nil, safe("provider_request_failed")
	}
	ctx = m.withCallObserver(ctx)
	value, e := m.Policy.Run(ctx, modelservice.Request{Role: request.Role, ToolNames: names, HasImages: hasImages, SingleAttempt: request.SingleAttempt}, m.asyncInvocation(func(ctx context.Context, attempt modelservice.Attempt, complete func(any, error)) {
		if request.FirstContent != nil {
			first := attempt.FirstContent
			attempt.FirstContent = func() { first(); request.FirstContent() }
		}
		if err := checkModelRead(ctx); err != nil {
			complete(nil, err)
			return
		}
		if !modelservice.IsBuiltin(attempt.Candidate.Provider.Protocol) {
			if request.NativeOnly {
				complete(nil, safe("protocol_operation_unsupported"))
				return
			}
			value, err := m.completeV1(ctx, attempt, request, expanded)
			if err == nil && value != nil {
				observeCallUsage(ctx, value.Usage)
			}
			complete(value, err)
			return
		}
		model := attempt.Candidate.Model
		provider, ok := m.Providers[model.ProviderID]
		if !ok {
			complete(nil, safe("provider_not_configured"))
			return
		}
		if provider.Protocol != attempt.Candidate.Provider.Protocol {
			complete(nil, safe("provider_configuration_changed"))
			return
		}
		cache := modelservice.IsPlannerRole(attempt.Candidate.Role) && providerwire.SupportsOpenAIPromptBreakpoints(provider.Protocol, provider.BaseURL, model.APIModelName, m.CacheModes[model.ID])
		hasBreakpoint := false
		for _, msg := range expanded {
			if msg["promptCacheBreakpoint"] == true {
				hasBreakpoint = true
			}
		}
		cache = cache && hasBreakpoint
		stream := model.Streaming == nil || *model.Streaming
		wireMessages := expanded
		if provider.Protocol == "openai-responses" && len(expanded) > 0 && expanded[0]["role"] == "system" {
			wireMessages = append([]map[string]any(nil), expanded...)
			wireMessages[0] = maps.Clone(expanded[0])
			wireMessages[0]["role"] = "developer"
		}
		sendChoice := providerwire.NoReplyerSend
		if request.Role == "replyer" {
			sendChoice = providerwire.RequireReplyerSend
			if model.ForceReplyTool != nil && !*model.ForceReplyTool {
				sendChoice = providerwire.AutoReplyerSend
			}
		}
		body, err := providerwire.BuildRequest(provider.Protocol, model.APIModelName, wireMessages, request.Tools, cache, stream, sendChoice)
		if err != nil {
			complete(nil, safe(err.Error()))
			return
		}
		if provider.Protocol == "openai-responses" {
			if cache {
				// Mark only reusable history. The final turn-specific instruction,
				// clock and retrieved data should not incur cache-write charges.
				body["prompt_cache_options"] = map[string]any{"mode": "explicit"}
			}
			owners := map[uintptr]*Message{}
			for _, message := range request.Messages {
				owners[uintptr(reflect.ValueOf(message.Visible).UnsafePointer())] = message
			}
			input := []any{}
			for _, row := range wireMessages {
				owner := owners[uintptr(reflect.ValueOf(row).UnsafePointer())]
				if row["role"] != "tool" && owner != nil && owner.owner == owner && owner.router == m && owner.modelID == model.ID {
					input = append(input, owner.output...)
					continue
				}
				encoded, err := providerwire.ResponsesInput([]map[string]any{row}, cache)
				if err != nil {
					complete(nil, safe(err.Error()))
					return
				}
				for _, v := range encoded {
					input = append(input, v)
				}
			}
			body["input"] = input
		}

		path := "chat/completions"
		if provider.Protocol == "openai-responses" {
			path = "responses"
		}
		descriptor := Descriptor{ProviderID: provider.ID, ModelID: model.ID, Protocol: provider.Protocol, APIModelName: model.APIModelName, Operation: "complete", Role: attempt.Candidate.Role, Prices: m.Prices[model.ID]}
		// Only BuildRequest's exact sole-send guard can emit this explicit choice.
		allowPlainReply := sendChoice == providerwire.AutoReplyerSend && body["tool_choice"] == string(providerwire.AutoReplyerSend)
		m.nativeCompletion(Request{Provider: provider, Path: path, Body: body, allowPlainReply: allowPlainReply, Descriptor: &descriptor, diagnostic: func(ctx context.Context, c *Completion, secrets []string) {
			m.captureDiagnostic(ctx, attempt.Candidate.Role, expanded, c, false, secrets)
		}}, model.ID, wireNames)(ctx, attempt, complete)

	}))
	if e != nil {
		return nil, e
	}
	result, ok := value.(*Completion)
	if !ok {
		return nil, safe("invalid_provider_response")
	}
	return result, nil
}

// Release is explicit when the assistant leaves its owning conversation.
func (m *Message) Release() error {
	if m == nil || m.owner != m {
		return nil
	}
	if m.continuation != nil {
		return m.continuation.Release()
	}
	return nil
}

func (m *NativeModels) nativeCompletion(r Request, modelID string, wireNames map[string]string) modelservice.Invocation {
	return m.asyncInvocation(func(ctx context.Context, attempt modelservice.Attempt, complete func(any, error)) {
		r.FirstContent = attempt.FirstContent
		r.streamIdle = time.Duration(attempt.TimeoutMS) * time.Millisecond
		secrets := append([]string{}, r.diagnosticSecrets...)
		r.credentialUsed = func(value string) {
			if value != "" {
				secrets = append(secrets, value)
			}
		}
		var upstream upstreamDiagnostic
		r.failureDiagnostic = &upstream
		result, err := m.Client.Request(ctx, r)
		if retry, ok := err.(*imageRetry); ok {
			retry.request.diagnosticSecrets = secrets
			complete(nil, modelservice.RescheduleNativeImage(m.nativeCompletion(retry.request, modelID, wireNames)))
			return
		}
		if err != nil {
			complete(nil, err)
			return
		}

		var parsed map[string]any
		if r.Provider.Protocol == "openai-responses" {
			parsed, err = providerwire.ParseResponses(result, wireNames)
		} else {
			parsed, err = providerwire.ParseChat(result, wireNames)
		}
		if err != nil {
			complete(nil, safe(err.Error()).WithUpstream(upstream.detail()))
			return
		}
		text, _ := parsed["text"].(string)
		calls, _ := parsed["toolCalls"].([]any)
		usage, _ := parsed["usage"].(map[string]any)
		summary, _ := parsed["responseSummary"].(map[string]any)
		assistant := &Message{Visible: map[string]any{"role": "assistant", "content": text, "toolCalls": calls}}
		if r.Provider.Protocol == "openai-responses" {
			assistant.owner = assistant
			assistant.router = m
			assistant.modelID = modelID
			assistant.output, _ = result["output"].([]any)
		}
		completion := &Completion{Text: text, ToolCalls: calls, Usage: usage, ModelID: modelID, Assistant: assistant, Summary: summary}
		if r.allowPlainReply && len(calls) == 0 {
			completion.PlainReplyText = finalAssistantText(assistant.output)
		}
		if r.diagnostic != nil {
			r.diagnostic(ctx, completion, secrets)
		}
		observeCallUsage(ctx, usage)
		complete(completion, nil)
	})
}

// Scheduler starters must return promptly; network and isolate work settle only
// when their actual operation ends. Panics cannot strand an admitted slot.
func asyncInvocation(invoke modelservice.Invocation) modelservice.Invocation {
	return func(ctx context.Context, a modelservice.Attempt, done func(any, error)) {
		go func() {
			defer func() {
				if recover() != nil {
					done(nil, safe("provider_request_failed"))
				}
			}()
			invoke(ctx, a, done)
		}()
	}
}

func (c *Completion) Release() error {
	if c == nil {
		return nil
	}
	return c.Assistant.Release()
}
