package memeengine

import (
	"context"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
)

func TestPlannerPromptBreakpointsUsePinnedTurnConfiguration(t *testing.T) {
	var reads int
	root := &providertransport.NativeModels{Router: func(context.Context) (*providertransport.NativeModels, error) {
		reads++
		mode := "auto"
		if reads > 1 {
			mode = "off"
		}
		policy, err := modelservice.New(modelservice.Config{
			Providers: []modelservice.Provider{{ID: "p", Protocol: "openai-responses"}},
			Models:    []modelservice.Model{{ID: "m", ProviderID: "p", APIModelName: "gpt-6.2-astra", Capabilities: []string{"text", "tools"}}},
			Routes:    []modelservice.Route{{Role: "planner", OrderedModelIDs: []string{"m"}}},
		}, modelservice.Options{})
		if err != nil {
			return nil, err
		}
		return &providertransport.NativeModels{
			Policy: policy, Client: &providertransport.Client{},
			Providers:  map[string]providertransport.Provider{"p": {ID: "p", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1"}},
			CacheModes: map[string]string{"m": mode},
		}, nil
	}}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if e := root.CloseAndWait(ctx); e != nil {
			t.Error(e)
		}
	})
	adapter := &RuntimeModels{Native: root}
	open := func() *botruntime.TurnContext {
		turn := &botruntime.TurnContext{}
		if err := adapter.BeginTurn(t.Context(), turn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := adapter.turnState(turn).ReleaseTurnState(); err != nil {
				t.Error(err)
			}
		})
		return turn
	}
	first, second := open(), open()
	if !adapter.PlannerPromptBreakpoints(first) || adapter.PlannerPromptBreakpoints(second) ||
		!adapter.PlannerPromptBreakpoints(first) || reads != 2 {
		t.Fatalf("cache capability changed inside the pinned turn or fetched config again; reads=%d", reads)
	}
}
