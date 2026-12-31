package externaladapter

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/pluginmanager"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
)

func TestSnowLumaFailedStartupReturnsNoLifetimeAndAllowsRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	path := filepath.Join(t.TempDir(), "snowluma.wasm")
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-buildmode=c-shared", "-o", path, "../../plugins/snowluma/portable-http")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build portable SnowLuma: %v %s", err, out)
	}
	artifact, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	host, err := plugins.NewWASMHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	if err := host.Enable(ctx, "snowluma", artifact); err != nil {
		t.Fatal(err)
	}
	call, err := host.BindCall("snowluma")
	if err != nil {
		t.Fatal(err)
	}
	owner := new(botruntime.Runtime)
	binding, err := Resolve(BindingPorts{Runtime: owner, Stopped: func(string) error { return nil }})(pluginmanager.V2AdapterDescriptor{PluginID: "snowluma", AdapterID: "snowluma", Wire: oneBotForwardWire})
	if err != nil {
		t.Fatal(err)
	}

	var reject atomic.Bool
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reject.Load() {
			http.Error(w, "synthetic private error body", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/get_login_info" {
			_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"user_id":42}}`))
			return
		}
		socket, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer socket.CloseNow()
		_, raw, err := socket.Read(ctx)
		if err != nil {
			return
		}
		var request struct{ Echo string }
		if json.Unmarshal(raw, &request) != nil {
			return
		}
		response, _ := json.Marshal(map[string]any{"status": "ok", "retcode": 0, "echo": request.Echo, "data": map[string]int{"user_id": 42}})
		if socket.Write(ctx, websocket.MessageText, response) != nil {
			return
		}
		_, _, _ = socket.Read(ctx)
	}))
	defer peer.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	for _, tc := range []struct{ transport, url, code string }{
		{"http", peer.URL, "http_action_failed"},
		{"websocket", "ws" + strings.TrimPrefix(peer.URL, "http"), "connection_failed"},
	} {
		t.Run(tc.transport, func(t *testing.T) {
			config, _ := json.Marshal(map[string]any{"transport": tc.transport, "url": tc.url, "accountId": "42", "eventPort": port})
			input := pluginmanager.BuiltinRuntimeInput{ID: "snowluma", Config: config, Host: host, CallGuest: call, Life: ctx, Secret: func(context.Context, string) (string, bool, error) { return "synthetic-token", true, nil }}
			reject.Store(true)
			got, err := binding.Start(ctx, input)
			if got != nil {
				t.Fatalf("failed start returned a nonnil interface (%T); manager would call Dispose on its nil pointer", got)
			}
			var startup *pluginmanager.StartupError
			if !errors.As(err, &startup) || startup.Code != tc.code || startup.HTTPStatus != http.StatusUnauthorized {
				t.Fatalf("lost startup reason: %+v (%v)", startup, err)
			}
			reject.Store(false)
			got, err = binding.Start(ctx, input)
			if err != nil || got == nil {
				t.Fatalf("retry after failure: %v", err)
			}
			if err := got.CloseAndWait(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
