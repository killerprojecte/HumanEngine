package providertransport

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/providerwire"
)

type openAIFixtureTransport struct {
	target *url.URL
	tls    http.RoundTripper
}

func (c openAIFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.openai.com" || r.URL.Scheme != "https" {
		return nil, fmt.Errorf("unexpected fixture destination %s", r.URL)
	}
	target := r.Clone(r.Context())
	target.URL.Scheme, target.URL.Host = c.target.Scheme, c.target.Host
	return c.tls.RoundTrip(target)
}

func officialFixture(t *testing.T, handler http.HandlerFunc) (*Client, Provider) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := *server.Client()
	httpClient.Transport = openAIFixtureTransport{target, httpClient.Transport}
	return &Client{HTTP: &httpClient, Credentials: testCredentials("configured-fixture"), Budgets: ExplicitOff{}},
		Provider{ID: "fixture", Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1"}
}

func TestOfficialOpenAISDKPreservesWireAndConfiguration(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "ignored-fixture")
	t.Setenv("OPENAI_BASE_URL", "https://ignored.invalid/v1")
	t.Setenv("OPENAI_ORG_ID", "ignored-org")
	for _, tc := range []struct {
		name, path, protocol, reply string
		body                        map[string]any
	}{
		{"models", "models", "openai-chat", `{"data":[{"id":"fixture"}]}`, nil},
		{"embeddings", "embeddings", "openai-responses", `{"data":[{"index":0,"embedding":[0.3]}]}`, map[string]any{"model": "fixture", "input": []string{"text"}, "dimensions": 1}},
		{"chat-json-fallback", "chat/completions", "openai-chat", `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`, map[string]any{"model": "fixture", "stream": true, "stream_options": map[string]any{"include_usage": true}}},
		{"responses", "responses", "openai-responses", `{"status":"completed","output":[]}`, map[string]any{"model": "fixture", "store": false, "include": []string{"reasoning.encrypted_content"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			c, p := officialFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if !strings.HasPrefix(r.UserAgent(), "OpenAI/Go ") || r.Header.Get("Authorization") != "Bearer configured-fixture" || r.Header.Get("OpenAI-Organization") != "" {
					t.Errorf("not the configured SDK request: %s %s", r.URL, r.UserAgent())
				}
				if r.URL.Path != "/v1/"+tc.path {
					t.Errorf("path %s", r.URL.Path)
				}
				if tc.body == nil {
					if r.Method != http.MethodGet {
						t.Errorf("method %s", r.Method)
					}
				} else {
					got, _ := io.ReadAll(r.Body)
					want, _ := providerwire.EncodeJSON(tc.body)
					if !bytes.Equal(got, want) || r.Method != http.MethodPost {
						t.Errorf("wire %s want %s", got, want)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.reply)
			})
			p.Protocol = tc.protocol
			got, err := c.Request(t.Context(), Request{Provider: p, Path: tc.path, Body: tc.body})
			encoded, _ := providerwire.EncodeJSON(got)
			if err != nil || len(got) == 0 || requests.Load() != 1 {
				t.Fatalf("response %s, attempts %d, error %v", encoded, requests.Load(), err)
			}
		})
	}
}

func TestOfficialOpenAISDKRetryAfterAndOneNetworkAttempt(t *testing.T) {
	var calls atomic.Int32
	c, p := officialFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, "not JSON and not a diagnostic")
	})
	_, e := c.Request(t.Context(), Request{Provider: p, Path: "models"})
	err, ok := e.(*modelservice.ModelError)
	if !ok || err.Status == nil || *err.Status != 429 || !err.Retryable || err.RetryAfterMS == nil || *err.RetryAfterMS != 2000 || calls.Load() != 1 {
		t.Fatalf("calls %d, failure %+v", calls.Load(), e)
	}
}

func TestOfficialOpenAISDKFirstContentAndInterruptedStream(t *testing.T) {
	c, p := officialFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\r\n\r\n")
	})
	progress := 0
	_, e := c.Request(t.Context(), Request{Provider: p, Path: "chat/completions", Body: map[string]any{"stream": true}, FirstContent: func() { progress++ }})
	err, ok := e.(*modelservice.ModelError)
	if !ok || err.Code != "provider_stream_interrupted" || err.Retryable || !modelservice.StopsFallback(err) || progress != 1 {
		t.Fatalf("progress %d, failure %v", progress, e)
	}
}

func TestSDKSlowFailureKeepsHeaderStatusWithoutFetchingAgain(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	c, p := officialFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		_, _ = io.WriteString(w, `{"error":`)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	defer close(release)
	finished := make(chan error, 1)
	go func() { _, err := c.Request(t.Context(), Request{Provider: p, Path: "models"}); finished <- err }()
	select {
	case err := <-finished:
		var m *modelservice.ModelError
		if !errors.As(err, &m) || m.Code != "provider_http_503" || !m.Retryable || calls.Load() != 1 {
			t.Fatal(err, calls.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("diagnostic read blocked the request")
	}
}
