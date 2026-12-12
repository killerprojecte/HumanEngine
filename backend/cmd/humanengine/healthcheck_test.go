package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRuntimeProbe(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.RequestURI() != "/api/status?probe=ready" {
			t.Errorf("unexpected probe: %s %s", r.Method, r.URL)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer fixture":
			w.WriteHeader(204)
		case "Bearer redirected":
			http.Redirect(w, r, "/unexpected", http.StatusFound)
		case "Bearer blocked":
			w.WriteHeader(503)
		default:
			t.Error("unexpected credentials")
		}
	}))
	defer peer.Close()
	if !runtimeReady(peer.URL, "fixture") || runtimeReady(peer.URL, "") || runtimeReady(peer.URL, "redirected") || runtimeReady(peer.URL, "blocked") {
		t.Fatal("unexpected readiness result")
	}
}
