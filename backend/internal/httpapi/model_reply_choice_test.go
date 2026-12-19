package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestModelReplyToolOptionPersistsAcrossAPI(t *testing.T) {
	s, db, _, _, _ := configurationFixture(t)
	request := func(method, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/models", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer synthetic-config-token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s status=%d: %s", method, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	raw := `{"providers":[{"id":"p","name":"Test","protocol":"openai-responses","baseUrl":"https://synthetic.invalid","credentialEnv":""}],"models":[{"id":"old","displayName":"Old","apiModelName":"a","providerId":"p","capabilities":["text","tools"]},{"id":"optional","displayName":"Optional","apiModelName":"b","providerId":"p","capabilities":["text","tools"],"forceReplyTool":false}],"routes":[]}`
	check := func(body string, want bool) {
		t.Helper()
		var got struct{ Models []map[string]any }
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Models) != 2 || got.Models[0]["forceReplyTool"] != nil || got.Models[1]["forceReplyTool"] != want {
			t.Fatalf("model option changed: %v", got.Models)
		}
	}
	request("PUT", raw, 200)
	check(request("GET", "", 200), false)
	var durable string
	if err := db.QueryRow("SELECT value FROM config WHERE key='models'").Scan(&durable); err != nil {
		t.Fatal(err)
	}
	check(durable, false)
	request("PUT", strings.Replace(raw, `"forceReplyTool":false`, `"forceReplyTool":"false"`, 1), 400)
	check(request("GET", "", 200), false)
	request("PUT", strings.Replace(raw, `"forceReplyTool":false`, `"forceReplyTool":true`, 1), 200)
	check(request("GET", "", 200), true)
}
