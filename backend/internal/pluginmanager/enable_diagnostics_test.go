package pluginmanager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
)

type enableLogCapture chan observability.Event

func (c enableLogCapture) Emit(event observability.Event) error {
	c <- event
	return nil
}

func TestEnableDiagnosticsLocateWaitingAndArtifactFailure(t *testing.T) {
	m, _, _ := queueManager(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wasm, err := plugins.NewWASMHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wasm.Close(context.Background()) })
	if err = m.WithWASM(wasm); err != nil {
		t.Fatal(err)
	}
	const id = "diagnostic-fixture"
	const requestID = "enable-request"
	if err = m.RegisterBuiltin(BuiltinDescriptor{
		Manifest:     []byte(`{"apiVersion":2,"id":"diagnostic-fixture","name":"Fixture","version":"1","capabilities":["tool"],"configSchema":{"type":"object","additionalProperties":false}}`),
		LoadArtifact: func() ([]byte, error) { return nil, errors.New("private-artifact-detail") },
		Start: func(context.Context, BuiltinRuntimeInput) (BuiltinLifetime, error) {
			t.Fatal("enabled a plugin without an artifact")
			return nil, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	logs := make(enableLogCapture, 24)
	m.logs = logs
	prior := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(prior)
		}
	}()
	m.items[id].tail = prior
	result := make(chan error, 1)
	go func() { result <- m.Enable(ctx, id, requestID) }()
	select {
	case event := <-logs:
		if event.Stage != "wait_previous" || event.RequestID != requestID || event.Diagnostic.Status != "started" {
			t.Fatalf("waiting phase: %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("no waiting phase")
	}
	close(prior)
	released = true
	select {
	case err := <-result:
		if err == nil || err.Error() != "plugin_setup_failed" {
			t.Fatalf("expected classified startup failure, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("enable did not finish")
	}
	close(logs)
	var artifact, root bool
	for event := range logs {
		if event.RequestID != requestID || event.Module != "plugin:"+id {
			t.Fatalf("uncorrelated event: %+v", event)
		}
		if event.Stage == "read_artifact" && event.Diagnostic.Status == "started" {
			artifact = true
		}
		if event.Level == "error" {
			if event.Fields["phase"] != "read_artifact" || event.Diagnostic.Failure.Code != "plugin_setup_failed" {
				t.Fatalf("incorrect failure location: %+v", event)
			}
			root = true
		}
	}
	if !artifact || !root {
		t.Fatalf("missing artifact/failure diagnostics: %v/%v", artifact, root)
	}
}
