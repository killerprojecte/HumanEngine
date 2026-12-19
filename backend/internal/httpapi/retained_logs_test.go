package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func retainedFixture(t *testing.T) (*Server, *recovery.ReadPublisher) {
	t.Helper()
	s, db, a, _, _ := configurationFixture(t)
	logs := observability.New(nil, nil)
	s.logs = logs
	t.Cleanup(func() { logs.Close(context.Background()) })
	p, err := recovery.NewReadPublisher(context.Background(), db, a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.CloseAndWait(context.Background()) })
	if err = s.WithRetainedLogs(p); err != nil {
		t.Fatal(err)
	}
	s.token = "synthetic-token"
	return s, p
}
func retainedRequest(method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer synthetic-token")
	r.Header.Set("X-Request-ID", "synthetic-request")
	return r
}
func TestRetainedLogsActualSourceHTTP(t *testing.T) {
	data, err := os.ReadFile("testdata/retained-logs-http-source.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name, Path, Method, Text                 string
			Status, Count                            int
			Empty, BadAuth, NoAuth, NoToken, Failure bool
			ResponseHeaders                          map[string]*string
		}
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			s, publisher := retainedFixture(t)
			count := c.Count
			if count == 0 && !c.Empty {
				count = 2
			}
			for i := 0; i < count; i++ {
				level := "info"
				if i%2 != 0 {
					level = "error"
				}
				err = s.logs.Emit(observability.Event{ID: fmt.Sprint("row-", i), At: time.Date(2026, 11, 9, 0, 0, 0, 123000000, time.UTC), Level: level, Module: "synthetic", Code: fmt.Sprint("retained-", i), Fields: map[string]any{"counts": map[string]any{"items": i}, "payload": "中文<&>"}})
				if err != nil {
					t.Fatal(err)
				}
			}
			before := string(s.logs.RetainedJSON())
			r := retainedRequest(c.Method, c.Path)
			if c.BadAuth {
				r.Header.Set("Authorization", "Bearer wrong")
			}
			if c.NoAuth {
				r.Header.Del("Authorization")
			}
			if c.NoToken {
				s.token = ""
			}
			if c.Failure {
				if err = publisher.CloseAndWait(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != c.Status {
				t.Fatalf("got %d %s; want %d", w.Code, w.Body.String(), c.Status)
			}
			text := w.Body.String()
			if c.Failure {
				text = strings.ReplaceAll(text, "synthetic-request", "<request-id>")
			}
			got, want := any(text), any(c.Text)
			if w.Code == 200 && c.Method != "HEAD" {
				if err = json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if err = json.Unmarshal([]byte(c.Text), &want); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v; want %v", got, want)
			}
			if !c.Failure && string(s.logs.RetainedJSON()) != before {
				t.Fatal("read or unsupported verb mutated logs")
			}
			for k, v := range c.ResponseHeaders {
				expected := ""
				if v != nil {
					expected = *v
				}
				if w.Header().Get(k) != expected {
					t.Errorf("%s: %q != %q", k, w.Header().Get(k), expected)
				}
			}
		})
	}
}
func TestRetainedLogsBindingAndUnavailable(t *testing.T) {
	s, p := retainedFixture(t)
	other, _ := retainedFixture(t)
	if other.WithRetainedLogs(p) == nil {
		t.Fatal("accepted foreign owner")
	}
	if s.WithRetainedLogs(nil) == nil {
		t.Fatal("accepted missing publisher")
	}
	var missing *Server
	if missing.WithRetainedLogs(p) == nil {
		t.Fatal("accepted nil server")
	}
	original := s.logs
	s.logs = nil
	if s.WithRetainedLogs(p) == nil {
		t.Fatal("accepted missing logger")
	}
	s.logs = original
	for _, method := range []string{"GET", "HEAD"} {
		w := httptest.NewRecorder()
		s.ServeUnavailable(w, retainedRequest(method, "/api/logs"))
		if w.Code != 503 || (method == "HEAD" && w.Body.Len() != 0) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if err := p.CloseAndWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, retainedRequest("GET", "/api/logs"))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Request failed") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestRetainedLogsUnmigratedStatus(t *testing.T) {
	s, _ := retainedFixture(t)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, retainedRequest("GET", "/api/logs/status"))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "not yet migrated") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestRetainedLogsCanceledAndFailedTransport(t *testing.T) {
	s, _ := retainedFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &trackingResponse{header: make(http.Header)}
	s.ServeHTTP(w, retainedRequest("GET", "/api/logs").WithContext(ctx))
	if w.statusCalls != 0 || w.writeCalls != 0 {
		t.Fatal("canceled read touched transport")
	}
	w = &trackingResponse{header: make(http.Header), short: true}
	s.ServeHTTP(w, retainedRequest("GET", "/api/logs"))
	if w.status != 200 || w.statusCalls != 1 || w.writeCalls != 1 {
		t.Fatal("partial output retried", w)
	}
}

func TestRetainedLogsKeepsStructuredRootCausesAcrossModules(t *testing.T) {
	s, _ := retainedFixture(t)
	logs := observability.NewStoreLogger(observability.StoreLoggerOptions{Database: ":memory:"})
	t.Cleanup(func() { _ = logs.Close(t.Context()) })
	s.logs = logs
	rateLimit := observability.Failed("Model provider request failed", "model.request", "provider_http_429", nil)
	rateLimit.Failure.HTTPStatus = 429
	rateLimit.Failure.Retryable = new(true)
	events := []observability.Event{
		{Level: "error", Module: "model", Code: "model.failed", TurnID: "turn-7", Diagnostic: &observability.Diagnostic{
			Summary: "Model response stream failed", Operation: "read_sse", Status: "failed",
			Failure: &observability.Failure{Code: "provider_stream_missing_part", Detail: "SSE frame #7"},
		}},
		{Level: "warn", Module: "runtime", Code: "runtime.turn.failed", TurnID: "turn-7", Diagnostic: &observability.Diagnostic{
			Summary: "Turn stopped; see the root error for this turn.", Reference: true,
		}},
		{Level: "error", Module: "http", Code: "publication.failed", RequestID: "request-10", Diagnostic: observability.Failed(
			"HTTP response publication failed", "http.publish", "publication_failed", fmt.Errorf("PRIVATE_CANARY: %w", context.DeadlineExceeded),
		)},
		{Level: "error", Module: "model", Code: "model.failed", TurnID: "turn-rate-limit", Diagnostic: rateLimit},
		{Level: "error", Module: "plugin:snowluma", Code: "plugin_failed", RequestID: "request-11", Diagnostic: observability.Failed(
			"Plugin operation failed", "plugin.enable", "plugin_setup_failed", fmt.Errorf("PRIVATE_CANARY: %w", syscall.ECONNREFUSED),
		)},
	}
	for _, event := range events {
		if err := logs.Emit(event); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, retainedRequest("GET", "/api/logs"))
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE_CANARY") {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
	}
	var rows []struct {
		Module, Operation, Summary, Status, TurnID, RequestID string
		OutcomeSummary                                        bool
		RootCause                                             *observability.Failure
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(events) {
		t.Fatalf("got %d logs", len(rows))
	}
	plugin, limit, httpLog, summary, model := rows[0], rows[1], rows[2], rows[3], rows[4]
	if limit.RootCause == nil || limit.RootCause.HTTPStatus != 429 || limit.TurnID != "turn-rate-limit" ||
		!strings.Contains(w.Body.String(), `"retryable":true`) {
		t.Fatalf("rate limit: %+v", limit)
	}
	if plugin.RootCause == nil || plugin.RootCause.SystemCode != "ECONNREFUSED" || plugin.Operation != "plugin.enable" || plugin.RequestID != "request-11" {
		t.Fatalf("plugin: %+v", plugin)
	}
	if httpLog.RootCause == nil || httpLog.RootCause.Code != "deadline_exceeded" || httpLog.Status != "failed" || httpLog.RequestID != "request-10" {
		t.Fatalf("HTTP: %+v", httpLog)
	}
	if !summary.OutcomeSummary || summary.RootCause != nil || summary.TurnID != model.TurnID ||
		model.RootCause == nil || model.RootCause.Code != "provider_stream_missing_part" || model.RootCause.Detail != "SSE frame #7" ||
		strings.Contains(model.Summary, "SSE frame") {
		t.Fatalf("summary %+v; model %+v", summary, model)
	}
}

func TestRetainedLogsOverview(t *testing.T) {
	s, _ := retainedFixture(t)
	for i := 0; i < 7; i++ {
		if err := s.logs.Emit(observability.Event{ID: fmt.Sprint(i), Level: "info", Code: "synthetic"}); err != nil {
			t.Fatal(err)
		}
	}
	for query, count := range map[string]int{"?view=overview": 5, "": 7, "?view=overview&view=overview": 0, "?view=unknown": 0} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, retainedRequest("GET", "/api/logs"+query))
		if count == 0 {
			if w.Code != 400 {
				t.Fatal(query, w.Code)
			}
			continue
		}
		var rows []struct{ ID string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != count || rows[0].ID != "6" || rows[count-1].ID != fmt.Sprint(7-count) {
			t.Fatal(query, w.Code, rows)
		}
	}
}

func TestRetainedProviderMessageRequiresAdminAndPreservesFullDetail(t *testing.T) {
	s, _ := retainedFixture(t)
	logs := observability.NewStoreLogger(observability.StoreLoggerOptions{Database: ":memory:"})
	t.Cleanup(func() { _ = logs.Close(t.Context()) })
	s.logs = logs
	long := strings.Repeat("provider field diagnostic; ", 75) + `tool_choice: type "tool" and "any" are not supported for this model.`
	safe := &observability.Diagnostic{Summary: "Provider failure", Operation: "read_sse", Status: "failed",
		Failure: &observability.Failure{Code: "provider_stream_upstream_error", Detail: "SSE frame #3; Upstream: " + long}}
	if err := s.logs.Emit(observability.Event{Level: "error", Module: "model", Code: "model.failed", Diagnostic: safe,
		Fields: map[string]any{"upstreamMessage": long}}); err != nil {
		t.Fatal(err)
	}
	for _, auth := range []string{"", "Bearer wrong", "Bearer synthetic-token"} {
		r := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if auth != "Bearer synthetic-token" {
			if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "upstreamMessage") {
				t.Fatalf("unauthorized read: %d %s", w.Code, w.Body.String())
			}
			continue
		}
		var rows []struct {
			UpstreamMessage string
			RootCause       observability.Failure
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rows); w.Code != http.StatusOK || err != nil ||
			len(rows) != 1 || rows[0].UpstreamMessage != long || rows[0].RootCause.Detail != safe.Failure.Detail ||
			w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("authorized read did not preserve full detail: code=%d parseErr=%v rows=%d", w.Code, err, len(rows))
		}
	}
}
