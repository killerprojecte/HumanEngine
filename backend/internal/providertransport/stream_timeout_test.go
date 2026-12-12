package providertransport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelcalls"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
)

// A peer sends one meaningful delta, then only keepalives and metadata.
// The model operation must physically release its slot, not just stop waiting.
func TestNativeStreamIdleReleasesScheduler(t *testing.T) {
	for _, sdk := range []bool{false, true} {
		t.Run(fmt.Sprintf("sdk=%v", sdk), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var requests, stopped atomic.Int32
				provider := Provider{ID: "fixture", Protocol: "openai-responses", BaseURL: "https://synthetic.invalid/v1"}
				if sdk {
					provider.BaseURL = "https://api.openai.com/v1"
				}
				client := &Client{Credentials: testCredentials("fixture"), Budgets: ExplicitOff{}}
				client.HTTP = &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
					if requests.Add(1) > 4 {
						const ready = `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ready"}]}]}`
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(ready))}, nil
					}
					rd, wr := io.Pipe()
					go func() {
						defer wr.Close()
						fmt.Fprint(wr, `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"f","name":"messages__send","arguments":"{"}}`+"\n\n")
						tick := time.NewTicker(300 * time.Millisecond)
						defer tick.Stop()
						for {
							select {
							case <-r.Context().Done():
								stopped.Add(1)
								return
							case <-tick.C:
								fmt.Fprint(wr, ": ping\n\n"+`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":" "}`+"\n\n")
							}
						}
					}()
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: rd}, nil
				})}
				sched := scheduler.NewModelScheduler()
				timeout, role := float64(100), float64(10000)
				policy, err := modelservice.New(modelservice.Config{
					Providers: []modelservice.Provider{{ID: provider.ID, Protocol: provider.Protocol, TimeoutMS: &timeout}},
					Models:    []modelservice.Model{{ID: "primary", ProviderID: provider.ID, APIModelName: "synthetic", Capabilities: []string{"text"}}, {ID: "fallback", ProviderID: provider.ID, APIModelName: "alternate", Capabilities: []string{"text"}}},
					Routes:    []modelservice.Route{{Role: "planner", OrderedModelIDs: []string{"primary", "fallback"}, TimeoutMS: &role}},
				}, modelservice.Options{Scheduler: sched})
				if err != nil {
					t.Fatal(err)
				}
				var idle atomic.Int32
				m := &NativeModels{Policy: policy, Client: client, Providers: map[string]Provider{provider.ID: provider}, Calls: callSinkFunc(func(_ context.Context, e modelcalls.Observation) error {
					if e.FailureReason != nil && *e.FailureReason == "stream_idle_timeout" && e.FirstTokenKind != nil && *e.FirstTokenKind == "tool" && e.Usage == nil {
						idle.Add(1)
					}
					return nil
				})}
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				progress := make(chan struct{}, 4)
				done := make(chan error, 4)
				for range 4 {
					go func() {
						req := diagnosticRequest()
						req.Role = "planner"
						req.FirstContent = func() { progress <- struct{}{} }
						c, err := m.Complete(ctx, req)
						if c != nil {
							t.Error("partial tool was published")
						}
						done <- err
					}()
				}
				for range 4 {
					select {
					case <-progress:
					case err := <-done:
						t.Fatalf("ended before first delta: %v", err)
					case <-ctx.Done():
						t.Fatal("no progress")
					}
				}
				if sched.Status().Running != 4 {
					t.Fatal("did not saturate scheduler", sched.Status())
				}
				req := diagnosticRequest()
				req.Role = "planner"
				value, err := m.Complete(ctx, req)
				if err != nil || value.Text != "ready" || time.Since(start) != 5*time.Second {
					t.Fatalf("healthy fifth request blocked: %v, scheduler %+v", err, sched.Status())
				}
				defer value.Release()
				for range 4 {
					select {
					case err := <-done:
						if err == nil || err.Error() != "provider_stream_interrupted" || !modelservice.StopsFallback(err) || errors.Unwrap(err) == nil || errors.Unwrap(err).Error() != "provider_stream_idle_timeout" {
							t.Fatalf("lost stream timeout: %v / %v", err, errors.Unwrap(err))
						}
					case <-ctx.Done():
						t.Fatal("partial output still stuck")
					}
				}
				if err := m.CloseAndWait(ctx); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if requests.Load() != 5 || idle.Load() != 4 || stopped.Load() != 4 || sched.Status().Running != 0 || sched.Status().Queued != 0 {
					t.Fatalf("requests=%d idle=%d stopped=%d scheduler=%+v", requests.Load(), idle.Load(), stopped.Load(), sched.Status())
				}
			})
		})
	}
}

// Virtual time covers both a long healthy generation and an endless stream
// that would keep the idle timer alive forever. No live provider is contacted.
func TestNativeStreamGenerationWindow(t *testing.T) {
	for _, tc := range []struct {
		name              string
		count             int
		interval, elapsed time.Duration
		buffered          bool
		cause, settlement string
	}{
		{"long completion", 40, 15 * time.Second, 10 * time.Minute, false, "", "settle"},
		{"endless trickle", 150, 15 * time.Second, 30 * time.Minute, false, "provider_stream_total_timeout", "unknown"},
		{"late terminal usage", 1, 40 * time.Second, 40 * time.Second, true, "provider_stream_idle_timeout", "settle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				httpClient := &http.Client{Transport: diagnosticTransport(func(r *http.Request) (*http.Response, error) {
					rd, wr := io.Pipe()
					go func() {
						defer wr.Close()
						for range tc.count {
							if _, err := fmt.Fprint(wr, `data: {"choices":[{"index":0,"delta":{"content":"x"}}]}`+"\n\n"); err != nil {
								return
							}
							if tc.buffered {
								// A buffered transport can still finish after cancellation.
								time.Sleep(tc.interval)
								continue
							}
							select {
							case <-r.Context().Done():
								return
							case <-time.After(tc.interval):
							}
						}
						fmt.Fprint(wr, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":40,"total_tokens":50}}`+"\n\ndata: [DONE]\n\n")
					}()
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: rd}, nil
				})}
				ledger := &testLedger{}
				gate := &NativeGate{Ledger: ledger, Policy: func(context.Context) (BudgetPolicy, error) { return BudgetPolicy{}, nil }, Mode: "best_effort", MaxOutputTokens: 512}
				client := &Client{HTTP: httpClient, Credentials: testCredentials("fixture"), Budgets: &testBudgets{gate}}
				provider := Provider{ID: "fixture", Protocol: "openai-chat", BaseURL: "https://synthetic.invalid/v1"}
				first := 0
				start := time.Now()
				output, err := client.Request(t.Context(), Request{Provider: provider, Path: "chat/completions", Body: map[string]any{"stream": true}, FirstContent: func() { first++ }, Descriptor: &Descriptor{ProviderID: provider.ID, Protocol: provider.Protocol, ModelID: "m", Operation: "complete"}})
				if tc.cause != "" {
					if output != nil || errors.Unwrap(err) == nil || errors.Unwrap(err).Error() != tc.cause || time.Since(start) != tc.elapsed {
						t.Fatalf("expected finite lifetime: %v %v %v", err, errors.Unwrap(err), time.Since(start))
					}
				} else if err != nil || output["usage"] == nil || time.Since(start) != tc.elapsed {
					t.Fatalf("lost valid long output/usage: %v %v", err, time.Since(start))
				}
				if first != 1 || len(ledger.calls) != 3 || ledger.calls[2] != tc.settlement {
					t.Fatalf("first=%d ledger=%v", first, ledger.calls)
				}
			})
		})
	}
}
