//go:build linux && sqlite_fts5 && humanengine_icu

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestRuntimePreviewExternalSnowRedBag(t *testing.T) {
	// Test the actual production-profile binary, as the existing SnowLuma
	// launcher gate does; "-race" instruments the test harness, not guest JIT.
	binary := filepath.Join(t.TempDir(), "humanengine")
	build := exec.CommandContext(t.Context(), "go", "build", "-tags=sqlite_fts5,humanengine_icu", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build actual runtime: %v %s", err, out)
	}
	for _, tc := range []struct {
		name, transport, outcome, thank, exclusive  string
		supported, planReply, omitContext, priority bool
	}{
		{"http_supported_true", "http", "claimed", "", "", true, true, false, false},
		{"websocket_supported_true", "websocket", "claimed", "", "", true, false, false, false},
		{"http_supported_false", "http", "", "", "", false, false, false, false},
		{"websocket_supported_false", "websocket", "", "", "", false, false, false, false},
		{"http_claim_only_success", "http", "claimed", "yes", "", true, false, true, false},
		{"http_claim_failed", "http", "failed", "yes", "", true, false, false, false},
		{"websocket_claim_unconfirmed", "websocket", "not_confirmed", "yes", "", true, false, false, false},
		{"websocket_claim_unknown", "websocket", "unknown", "yes", "", true, false, false, false},
		{"http_claim_silent", "http", "claimed", "no", "", true, false, false, false},
		{"http_exclusive_bot", "http", "claimed", "yes", "bot", true, false, false, false},
		{"websocket_exclusive_other", "websocket", "", "", "other", true, false, false, false},
		{"http_exclusive_malformed", "http", "", "", "malformed", true, false, false, false},
		{"websocket_exclusive_missing", "websocket", "", "", "missing", true, false, false, false},
		{"http_priority_redbag", "http", "claimed", "yes", "", true, false, false, true},
		{"websocket_priority_exclusive_other", "websocket", "", "", "other", true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testExternalSnowRedBag(t, binary, tc.transport, tc.outcome, tc.thank, tc.exclusive, tc.supported, tc.planReply, tc.omitContext, tc.priority)
		})
	}
}

func testExternalSnowRedBag(t *testing.T, binary, transport, outcome, thank, exclusive string, supported, planReply, omitContext, priority bool) {
	reply := outcome == "claimed" && thank != "no"
	eligible := exclusive == "" || exclusive == "bot"
	availableTool := supported && eligible
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	args := launcherArgs(t)
	var root string
	for i, arg := range args {
		if arg == "--plugin-root" {
			root = args[i+1]
		}
	}
	build := exec.CommandContext(ctx, "make", "wasm-snowluma-http-preview", "SNOW_HTTP_PACKAGE_DIR="+root)
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build portable plugin: %v %s", err, out)
	}
	const token = "synthetic-redbag-token"
	const eventToken = "synthetic-redbag-event"
	const group = "812"
	const msg = "801"
	const wish = "Synthetic red bag wish"
	var probes, claims, sends, decisions, plans, dialogues atomic.Int32
	var accepted atomic.Bool
	socketReady := make(chan *websocket.Conn, 1)
	wireResponse := func(action string, params map[string]any) map[string]any {
		data := map[string]any{}
		result := map[string]any{"status": "ok", "retcode": 0, "data": data}
		switch action {
		case "get_login_info":
			data["user_id"] = 42
		case "get_group_info":
			data["group_id"] = 812
			data["group_name"] = "Synthetic group"
		case "get_stranger_info":
			data["user_id"] = 7
			data["nickname"] = "Synthetic sender"
		case "grab_red_bag":
			if len(params) == 0 {
				probes.Add(1)
				if supported {
					return map[string]any{"status": "failed", "retcode": 1400, "data": nil, "message": "Invalid param message_id: expected message_id or pc_body"}
				}
				return map[string]any{"status": "failed", "retcode": 1404, "data": nil, "message": "Unknown action"}
			}
			claims.Add(1)
			if !availableTool || len(params) != 2 || params["message_id"] != float64(801) || params["auto_accept_agreement"] != false {
				t.Errorf("unexpected or unsafe wallet claim: %+v", params)
				return map[string]any{"status": "failed", "retcode": 1400}
			}
			if outcome == "failed" {
				return map[string]any{"status": "failed", "retcode": 1400, "data": nil}
			}
			if outcome == "unknown" {
				return result
			}
			data["result"] = 0
			amount := "12"
			if outcome == "not_confirmed" {
				amount = "0"
			}
			data["received"] = map[string]any{"recv_uin": "42", "amount": amount, "uid": "private-wallet-receipt"}
			accepted.Store(outcome == "claimed")
		case "send_group_msg":
			sends.Add(1)
			if !reply || !accepted.Load() {
				t.Error("unexpected chat send")
			}
			data["message_id"] = 802
		default:
			// Profile reads may vary by the source fixture; no wallet action may be sent other than grab.
			if strings.Contains(action, "red_bag") {
				t.Errorf("unexpected wallet operation %s", action)
			}
			return map[string]any{"status": "failed", "retcode": 1404}
		}
		return result
	}
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "auth", 401)
			return
		}
		if transport == "http" {
			var params map[string]any
			if json.NewDecoder(r.Body).Decode(&params) != nil {
				http.Error(w, "bad action", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(wireResponse(strings.TrimPrefix(r.URL.Path, "/"), params))
			return
		}
		socket, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer socket.CloseNow()
		select {
		case socketReady <- socket:
		case <-ctx.Done():
			return
		}
		for {
			_, raw, err := socket.Read(ctx)
			if err != nil {
				return
			}
			var req struct {
				Action string
				Params map[string]any
				Echo   string
			}
			if json.Unmarshal(raw, &req) != nil {
				t.Error("invalid WS request")
				return
			}
			response := wireResponse(req.Action, req.Params)
			response["echo"] = req.Echo
			out, _ := json.Marshal(response)
			if socket.Write(ctx, websocket.MessageText, out) != nil {
				return
			}
		}
	}))
	defer peer.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Messages []struct{ Role, Content string }
			Tools    []struct{ Function struct{ Name string } }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad model request", 400)
			return
		}
		var user struct {
			Messages []struct {
				ID    string
				Parts []struct {
					Type, Description string
					RecipientIDs      []string
					Claimable         *bool
				}
			}
			PlanContract   struct{ TargetMessageIDs, ContextMessageIDs []string }
			ActionTools    []struct{ Name string }
			ActionReceipts []struct {
				ToolName, Status, AmountFen string
				ReplyOnSuccess              bool
			}
		}
		var payload string
		for _, m := range req.Messages {
			if m.Role == "user" {
				payload += m.Content + "\n"
				_ = json.Unmarshal([]byte(m.Content), &user)
			}
		}
		for _, marker := range []string{"private-wallet-auth", "private-wallet-body", "private-wallet-reserve", "private-wallet-receipt", "send_red_bag", "get_red_bag_password_list"} {
			if strings.Contains(payload, marker) {
				t.Errorf("private or prohibited payload reached model: %s", marker)
			}
		}
		offered := func(name string) bool {
			for _, tool := range req.Tools {
				if tool.Function.Name == name {
					return true
				}
			}
			return false
		}
		expectedModel := "redbag-fixture"
		if priority && eligible && (offered("participation__decide") || offered("reply__plan")) {
			expectedModel = "priority-fixture"
		}
		if req.Model != expectedModel {
			t.Errorf("model routing got %s want %s", req.Model, expectedModel)
		}
		name := ""
		var arguments any
		switch {
		case offered("participation__decide"):
			decisions.Add(1)
			hint := false
			for _, m := range req.Messages {
				if m.Role == "system" && strings.Contains(m.Content, "consider claiming it, choose reply") {
					hint = true
				}
			}
			if hint != availableTool {
				t.Errorf("wrong red bag decision hint: got %t, want %t", hint, availableTool)
			}
			target := ""
			for _, m := range user.Messages {
				for _, p := range m.Parts {
					if p.Type == "redbag" && p.Description == wish {
						target = m.ID
						if exclusive == "" {
							if p.Claimable != nil || len(p.RecipientIDs) != 0 {
								t.Error("ordinary red bag became exclusive")
							}
						} else {
							if p.Claimable == nil || *p.Claimable != eligible {
								t.Errorf("wrong exclusive claimability: %v", p.Claimable)
							}
							switch exclusive {
							case "bot":
								if len(p.RecipientIDs) != 1 || p.RecipientIDs[0] != "bot" {
									t.Errorf("wrong self recipient: %v", p.RecipientIDs)
								}
							case "other":
								if len(p.RecipientIDs) != 1 || p.RecipientIDs[0] == "bot" || p.RecipientIDs[0] == "77" {
									t.Errorf("wrong scoped other recipient: %v", p.RecipientIDs)
								}
							default:
								if len(p.RecipientIDs) != 0 {
									t.Errorf("malformed recipient list propagated: %v", p.RecipientIDs)
								}
							}
						}
					}
				}
			}
			if target == "" {
				t.Errorf("model did not receive structured red bag: %s", payload)
				http.Error(w, "missing redbag", 400)
				return
			}
			name = "participation__decide"
			arguments = map[string]any{"action": "reply", "reasonCode": "synthetic red bag", "targetMessageIds": []string{target}}
		case offered("reply__plan"):
			plans.Add(1)
			available := false
			for _, tool := range user.ActionTools {
				if tool.Name == "redbag.claim" {
					available = true
				}
			}
			if available != availableTool {
				t.Errorf("wrong claim capability: got %t, want %t; %s", available, availableTool, payload)
				http.Error(w, "wrong capability", 400)
				return
			}
			name = "reply__plan"
			actions := []any{}
			if availableTool {
				claimArgs := map[string]any{"messageId": user.PlanContract.TargetMessageIDs[0]}
				if thank != "" {
					claimArgs["replyOnSuccess"] = thank == "yes"
				}
				actions = append(actions, map[string]any{"toolName": "redbag.claim", "arguments": claimArgs})
			}
			choice := "noReply"
			if planReply {
				choice = "reply"
			}
			targets, contexts := user.PlanContract.TargetMessageIDs, user.PlanContract.ContextMessageIDs
			if omitContext {
				targets, contexts = []string{}, []string{}
			}
			arguments = map[string]any{"action": choice, "deliveryTool": "messages.send", "targetMessageIds": targets, "contextMessageIds": contexts, "strategy": "Claim the synthetic red bag and thank the sender if confirmed.", "constraints": []any{}, "facts": []any{}, "assets": []any{}, "emoji": []any{}, "actions": actions}
		case offered("messages__send"):
			dialogues.Add(1)
			ok := false
			for _, receipt := range user.ActionReceipts {
				if receipt.ToolName == "redbag.claim" && receipt.Status == "claimed" && receipt.AmountFen == "12" && receipt.ReplyOnSuccess {
					ok = true
				}
			}
			seenRedBag := false
			for _, m := range user.Messages {
				for _, p := range m.Parts {
					if p.Type == "redbag" && p.Description == wish {
						seenRedBag = true
					}
				}
			}
			hint := false
			for _, m := range req.Messages {
				if m.Role == "system" && strings.Contains(m.Content, "Thank the sender naturally for confirmed redbag.claim receipts") {
					hint = true
				}
			}
			if !reply || !ok || !hint || !seenRedBag {
				t.Errorf("incorrect claim receipt or thank-you context: %s", payload)
				http.Error(w, "missing receipt", 400)
				return
			}
			name = "messages__send"
			arguments = map[string]any{"operationId": "redbag-reply", "segments": []any{map[string]any{"parts": []any{map[string]any{"type": "text", "text": "Synthetic thanks"}}}}}
		default:
			http.Error(w, "unexpected model call", 400)
			return
		}
		raw, _ := json.Marshal(arguments)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}}]}`, name, name, raw)
	}))
	defer model.Close()
	proc, logs, done := runtimeCommandWithPlugin(t, args, "snowluma-http.v2.json", binary)
	addr := runtimeAddress(t, logs, done)
	defer func() { _ = proc.Process.Signal(syscall.SIGTERM); waitCommandExit(t, logs, done) }()
	t.Cleanup(func() {
		if t.Failed() {
			l := logs.snapshot()
			if len(l) > 10000 {
				l = l[len(l)-10000:]
			}
			t.Log(l)
		}
	})
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(commandRequest(t, addr, "GET", "/api/settings", nil, 200), &settings); err != nil {
		t.Fatal(err)
	}
	settings["promptContextWindowEnabled"] = json.RawMessage("true")
	settings["debounceMs"] = json.RawMessage("0")
	settings["groupTurnCooldownMs"] = json.RawMessage("0")
	sraw, _ := json.Marshal(settings)
	commandRequest(t, addr, "PUT", "/api/settings", sraw, 200)
	models := fmt.Sprintf(`{"providers":[{"id":"redbag","name":"Synthetic","protocol":"openai-chat","baseUrl":%q,"retryCount":0,"timeoutMs":5000}],"models":[{"id":"redbag","displayName":"Fixture","providerId":"redbag","apiModelName":"redbag-fixture","capabilities":["text","tools"]}],"routes":[{"role":"planner","orderedModelIds":["redbag"],"timeoutMs":7000},{"role":"replyer","orderedModelIds":["redbag"],"timeoutMs":7000}]}`, model.URL+"/v1")
	if priority {
		var config map[string]any
		if err := json.Unmarshal([]byte(models), &config); err != nil {
			t.Fatal(err)
		}
		config["models"] = append(config["models"].([]any), map[string]any{
			"id": "priority", "displayName": "Fast fixture", "providerId": "redbag", "apiModelName": "priority-fixture", "capabilities": []string{"text", "tools"},
		})
		config["routes"] = append(config["routes"].([]any), map[string]any{
			"role": "priority-planner", "orderedModelIds": []string{"priority"}, "timeoutMs": 7000,
		})
		raw, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		models = string(raw)
	}
	commandRequest(t, addr, "PUT", "/api/models", []byte(models), 200)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	endpoint := peer.URL
	if transport == "websocket" {
		endpoint = "ws" + strings.TrimPrefix(endpoint, "http")
	}
	config, _ := json.Marshal(map[string]any{"transport": transport, "url": endpoint, "accountId": "42", "eventPort": port, "token": token, "eventToken": eventToken})
	commandRequest(t, addr, "PUT", "/api/plugins/snowluma/config", config, 200)
	enableCtx, stopEnable := context.WithTimeout(ctx, 30*time.Second)
	commandRequestContext(t, enableCtx, addr, "PUT", "/api/plugins/snowluma/enabled", []byte(`{"enabled":true}`), 200)
	stopEnable()
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	scene := snowLaneScene(group, encode)
	scenePath := "/api/scenes/" + url.PathEscape(scene)
	sceneConfig := fmt.Sprintf(`{"id":%q,"adapterId":"snowluma","accountId":"42","platformSceneId":%q,"kind":"group","name":"Red bag fixture","participationEnabled":true,"learningEnabled":false,"proactiveEnabled":false}`, scene, group)
	commandRequest(t, addr, "PUT", scenePath, []byte(sceneConfig), 200)
	extra := ""
	if exclusive != "" {
		extra = `,"red_channel":1024,"msg_type":8`
		switch exclusive {
		case "bot":
			extra += `,"grap_uin":["42"]`
		case "other":
			extra += `,"grap_uin":["77"]`
		case "malformed":
			extra += `,"grap_uin":"not-json"`
		}
	}
	raw := []byte(fmt.Sprintf(`{"post_type":"message","message_type":"group","self_id":42,"group_id":%s,"user_id":7,"message_id":%s,"time":%d,"message":[{"type":"redbag","data":{"title":%q,"authkey":"private-wallet-auth","pc_body":"private-wallet-body","pb_reserve":"private-wallet-reserve"%s}}]}`, group, msg, time.Now().Unix(), wish, extra))
	if transport == "http" {
		mac := hmac.New(sha1.New, []byte(eventToken))
		_, _ = mac.Write(raw)
		request, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/onebot/events", port), bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Self-ID", "42")
		request.Header.Set("X-Signature", fmt.Sprintf("sha1=%x", mac.Sum(nil)))
		res, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatalf("event response: %d", res.StatusCode)
		}
	} else {
		select {
		case socket := <-socketReady:
			if err := socket.Write(ctx, websocket.MessageText, raw); err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("missing socket")
		}
	}
	wantClaims, wantSends := int32(0), int32(0)
	if availableTool {
		wantClaims = 1
	}
	wantProbes := int32(0)
	if eligible {
		wantProbes = 1
	}
	if reply {
		wantSends = 1
	}
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		if plans.Load() > 0 && claims.Load() == wantClaims && sends.Load() == wantSends {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("wrong redbag progress decisions/plans/probes/claims/sends %d/%d/%d/%d/%d", decisions.Load(), plans.Load(), probes.Load(), claims.Load(), sends.Load())
		}
	}
	turnStatus := "skipped"
	if reply {
		turnStatus = "completed"
	}
	waitRuntimeLog(t, logs, fmt.Sprintf(`"code":"runtime.turn.%s","sceneId":%q`, turnStatus, scene), done)
	history := commandRequest(t, addr, "GET", scenePath+"/history?source=local", nil, 200)
	if !bytes.Contains(history, []byte(wish)) || !bytes.Contains(history, []byte(`"type":"redbag"`)) || bytes.Contains(history, []byte("private-wallet-")) {
		t.Fatalf("bad history: %s", history)
	}
	if priority {
		var history struct {
			Items []struct{ Role, APIModelName string }
		}
		raw := commandRequest(t, addr, "GET", "/api/model-calls?role=priority-planner", nil, 200)
		if err := json.Unmarshal(raw, &history); err != nil {
			t.Fatal(err)
		}
		want := 0
		if eligible {
			want = 2
		}
		if len(history.Items) != want {
			t.Fatalf("priority model call history: got %d want %d, %s", len(history.Items), want, raw)
		}
		for _, call := range history.Items {
			if call.Role != "priority-planner" || call.APIModelName != "priority-fixture" {
				t.Fatalf("wrong priority call receipt: %+v", call)
			}
		}
	}
	if probes.Load() != wantProbes || claims.Load() != wantClaims || sends.Load() != wantSends || dialogues.Load() != wantSends || decisions.Load() != 1 || plans.Load() != 1 {
		t.Fatalf("unexpected decision/plan/probe/claim/send/dialogue count: %d %d %d %d %d %d", decisions.Load(), plans.Load(), probes.Load(), claims.Load(), sends.Load(), dialogues.Load())
	}
}
