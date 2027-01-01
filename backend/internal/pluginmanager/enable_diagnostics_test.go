package pluginmanager

import (
	"net"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"syscall"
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

// A real WASM initializer traps before any plugin factory may run.
func TestEnableDiagnosticsRetainWASMTrap(t *testing.T) {
	m, _, _ := queueManager(t)
	ctx := t.Context()
	host, err := plugins.NewWASMHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	if err := m.WithWASM(host); err != nil {
		t.Fatal(err)
	}
	artifact := []byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 4, 1, 96, 0, 0, 3, 2, 1, 0, 5, 3, 1, 0, 1, 7, 15, 1, 11}
	artifact = append(artifact, []byte("_initialize")...)
	// A one-page memory; load a word at address 65536, exactly outside it.
	artifact = append(artifact, 0, 0, 10, 12, 1, 10, 0, 0x41, 0x80, 0x80, 0x04, 0x28, 2, 0, 0x1a, 0x0b)
	const id = "wasm-trap"
	if err := m.RegisterBuiltin(BuiltinDescriptor{
		Manifest:     []byte(`{"id":"wasm-trap","apiVersion":2,"configSchema":{"type":"object"}}`),
		LoadArtifact: func() ([]byte, error) { return artifact, nil },
		Start: func(context.Context, BuiltinRuntimeInput) (BuiltinLifetime, error) {
			t.Fatal("trapping guest activated")
			return nil, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	logs := make(enableLogCapture, 24)
	m.logs = logs
	err = m.Enable(ctx, id, "trap-request")
	if err == nil || err.Error() != "plugin_setup_failed" || host.Loaded(id) {
		t.Fatalf("invalid trap outcome: %v", err)
	}
	close(logs)
	var root *observability.Failure
	for e := range logs {
		if e.Level == "error" {
			if e.Stage != "load_wasm" || e.RequestID != "trap-request" {
				t.Fatalf("wrong correlation: %+v", e)
			}
			root = e.Diagnostic.Failure
		}
	}
	if root == nil || !strings.Contains(root.Detail, "instantiate:") || !strings.Contains(root.Detail, "wasm error: out of bounds memory access") || !strings.Contains(root.Detail, "wasm stack trace:") {
		t.Fatalf("lost WASM trap and stack: %+v", root)
	}
}

func TestEnableDiagnosticsRetainTransportCauseWithoutURL(t *testing.T) {
	m, _, _ := queueManager(t)
	ctx := t.Context()
	host, err := plugins.NewWASMHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	if err := m.WithWASM(host); err != nil {
		t.Fatal(err)
	}
	const id = "network-diagnostic"
	cause := &url.Error{Op: "Get", URL: "https://secret:token@private.example/", Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}}
	if err := m.RegisterBuiltin(BuiltinDescriptor{
		Manifest:     []byte(`{"id":"network-diagnostic","apiVersion":2,"configSchema":{"type":"object"}}`),
		LoadArtifact: func() ([]byte, error) { return nil, NewStartupErrorWithCause("connection_failed", nil, cause) },
		Start: func(context.Context, BuiltinRuntimeInput) (BuiltinLifetime, error) {
			t.Fatal("failed artifact loader started")
			return nil, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	logs := make(enableLogCapture, 24)
	m.logs = logs
	err = m.Enable(ctx, id, "network-request")
	var start *StartupError
	if !errors.As(err, &start) || start.Code != "connection_failed" || start.SystemCode != "ECONNREFUSED" {
		t.Fatalf("startup result: %+v", start)
	}
	wire, _ := json.Marshal(start)
	if strings.Contains(string(wire), "private.example") || strings.Contains(string(wire), "token") {
		t.Fatalf("public error leaked URL: %s", wire)
	}
	close(logs)
	var root *observability.Failure
	for e := range logs {
		if e.Level == "error" {
			root = e.Diagnostic.Failure
		}
	}
	if root == nil || root.Detail != syscall.ECONNREFUSED.Error() || root.SystemCode != "ECONNREFUSED" {
		t.Fatalf("lost transport reason: %+v", root)
	}
}
