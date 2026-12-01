package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability/logdelivery"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeLoggingKeepsSafeFailureCodeAndStage(t *testing.T) {
	output := new(applicationLogBuffer)
	logs := observability.NewStoreLogger(observability.StoreLoggerOptions{Database: ":memory:", Registry: logdelivery.NewRegistry(output)})
	a := &Application{options: Options{Logs: logs}}
	a.observeRuntime(botruntime.Event{SceneID: "scene", TurnID: "turn", Stage: "planner", Status: "failed", Reason: "stage_failed", FailureCode: "json_value_type_unsupported", Cause: errors.New("synthetic-sensitive-body")})
	if err := logs.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	actual := output.snapshot()
	for _, field := range []string{`"failureCode":"json_value_type_unsupported"`, `"stage":"planner"`, `"sceneId":"scene"`, `"turnId":"turn"`} {
		if !strings.Contains(actual, field) {
			t.Fatalf("missing diagnostic field %s: %s", field, actual)
		}
	}
	if strings.Contains(actual, "synthetic-sensitive-body") {
		t.Fatal("raw cause leaked")
	}
}

func TestModelLoggingAddsOnlyTheOptionalSafeStreamCause(t *testing.T) {
	output := new(applicationLogBuffer)
	logs := observability.NewStoreLogger(observability.StoreLoggerOptions{Database: ":memory:", Registry: logdelivery.NewRegistry(output)})
	a := &Application{options: Options{Logs: logs}}
	a.observeModel(modelservice.Event{Kind: "failed", ModelID: "stream", Code: "provider_stream_invalid", StreamCauseCode: "provider_stream_invalid_json"})
	a.observeModel(modelservice.Event{Kind: "failed", ModelID: "ordinary", Code: "provider_http_500"})
	if err := logs.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := output.snapshot()
	if strings.Count(got, `"code":"model.failed"`) != 2 || strings.Count(got, `"causeCode":`) != 1 ||
		!strings.Contains(got, `"causeCode":"provider_stream_invalid_json"`) || !strings.Contains(got, `"reason":"provider_http_500"`) {
		t.Fatalf("model failure logs: %s", got)
	}
}

func TestLoggingFailurePriorityAndDiagnosticsSurviveFileDelivery(t *testing.T) {
	logDir := t.TempDir()
	logs := observability.NewStoreLogger(observability.StoreLoggerOptions{
		Database: filepath.Join(logDir, "main.sqlite"),
		Registry: logdelivery.NewRegistry(new(applicationLogBuffer)),
		LookupEnv: func(name string) (string, bool) {
			if name == "HUMANENGINE_LOG_DIR" {
				return logDir, true
			}
			return "", false
		},
	})
	a := &Application{options: Options{Logs: logs}}
	a.observeModel(modelservice.Event{Kind: "attempt", ModelID: "model", Attempt: 1, MaxAttempts: 2, TimeoutMS: 30000})
	a.observeModel(modelservice.Event{Kind: "retry", ModelID: "model", Attempt: 1, MaxAttempts: 2, TimeoutMS: 30000, DelayMS: 1000})
	a.observeModel(modelservice.Event{Kind: "failed", ModelID: "model", Code: "provider_stream_invalid", StreamCauseCode: "provider_stream_invalid_json"})
	a.observeRuntime(botruntime.Event{Level: "error", Module: "extension", Code: "receive_failed", SceneID: "scene"})
	a.observeRuntime(botruntime.Event{Stage: "planner", Status: "failed", Reason: "stage_failed", FailureCode: "failure", Cause: errors.New("sensitive details"), SceneID: "scene", TurnID: "turn"})
	if err := logs.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logDir, "runtime.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sensitive details") {
		t.Fatal("raw error leaked into the durable log")
	}
	decoded := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		decoded[row["code"].(string)] = row
	}
	expected := map[string]map[string]any{
		"model.attempt":          {"level": "info", "attempt": float64(1)},
		"model.retry":            {"level": "warn", "maxAttempts": float64(2), "timeoutMs": float64(30000), "delayMs": float64(1000)},
		"model.failed":           {"level": "error", "reason": "provider_stream_invalid", "causeCode": "provider_stream_invalid_json"},
		"receive_failed":         {"level": "error", "module": "extension", "sceneId": "scene"},
		"runtime.planner.failed": {"level": "error", "reason": "stage_failed", "failureCode": "failure", "sceneId": "scene", "turnId": "turn", "stage": "planner"},
	}
	for code, fields := range expected {
		for key, want := range fields {
			if got := decoded[code][key]; got != want {
				t.Errorf("%s %s = %v; want %v", code, key, got, want)
			}
		}
	}
}
