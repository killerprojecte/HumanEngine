package main

import (
	"net/http"
	"time"
)

// Only the fixed loopback endpoint is used by the command. Never pass the
// admin credential through an environment proxy, a redirect or command args.
func runtimeReady(origin, token string) bool {
	if token == "" {
		return false
	}
	request, err := http.NewRequest(http.MethodHead, origin+"/api/status?probe=ready", nil)
	if err != nil {
		return false
	}
	request.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{
		Timeout:       4 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	response.Body.Close()
	return response.StatusCode == http.StatusNoContent
}
