package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability/logdelivery"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
	"github.com/killerprojecte/HumanEngine/backend/internal/topiccollation"
)

type applicationLogBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *applicationLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *applicationLogBuffer) snapshot() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func applicationOptions(t *testing.T) Options {
	t.Helper()
	collator, e := topiccollation.New("en-US")
	if errors.Is(e, topiccollation.ErrUnavailable) && os.Getenv("REQUIRE_ICU") == "" {
		t.Skip("native ICU profile required for actual application graph")
	}
	if e != nil {
		t.Fatal(e)
	}
	if e = collator.Close(); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"typing-delay", "web-read", "web-search", "snowluma"} {
		artifact, e := plugins.BuiltinArtifact(id)
		if e != nil || len(artifact) == 0 {
			t.Fatalf("native application profile requires built WASM %s: %v", id, e)
		}
	}
	root := t.TempDir()
	pluginRoot := filepath.Join(root, "plugins")
	if err := os.Mkdir(pluginRoot, 0700); err != nil {
		t.Fatal(err)
	}
	source := os.Getenv("HE_SOURCE_ROOT")
	if source == "" {
		var err error
		source, err = filepath.Abs("../../..")
		if err != nil {
			t.Fatal(err)
		}
	}
	extension := filepath.Join(source, "node_modules/sqlite-vec-linux-x64/vec0.so")
	if _, err := os.Stat(extension); err != nil {
		t.Fatal("genuine sqlite-vec required", err)
	}
	diagnostics := new(applicationLogBuffer)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log("synthetic application diagnostics:", diagnostics.snapshot())
		}
	})
	return Options{
		Installation: installation.Options{
			Database:           filepath.Join(root, "data/main.sqlite"),
			AuthorityDirectory: filepath.Join(root, "authority"),
			VectorExtension:    extension,
			SourceTimezone:     "UTC",
		},
		ImageLibrary: os.Getenv("HE_IMAGE_LIBRARY"),
		Locale:       "en-US",
		PluginRoot:   pluginRoot,
		AdminToken:   "synthetic-token",
		Entries:      []string{},
		Diagnostics:  diagnostics,
		LogRegistry:  logdelivery.NewRegistry(diagnostics),
	}
}

func sourceFixtureAuth(request *http.Request, authorized bool) {
	token := "synthetic-invalid-bearer"
	if authorized {
		token = "synthetic-token"
	}
	request.Header.Set("Authorization", "Bearer "+token)
}

func appRequest(t *testing.T, app *Application, method, path string, body any) any {
	t.Helper()
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer synthetic-token")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
	}
	value, err := jsjson.Parse(response.Body.String())
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func field(v any, key string) any {
	o, _ := v.(*jsjson.Object)
	if o == nil {
		return nil
	}
	out, _ := o.Get(key)
	return out
}

func TestApplicationStartupFailureReleasesInstallation(t *testing.T) {
	options := applicationOptions(t)
	bad := options
	bad.PackagedPluginRoot = filepath.Join(t.TempDir(), "missing-packaged-plugins")
	failed, err := Open(context.Background(), bad)
	if err == nil {
		if failed != nil {
			_ = failed.Shutdown(context.Background())
		}
		t.Fatal("expected packaged_plugin_directory_unreadable")
	}
	app, err := Open(context.Background(), options)
	if err != nil {
		t.Fatalf("clean reopen failed after startup error: %v", err)
	}
	if err = app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
