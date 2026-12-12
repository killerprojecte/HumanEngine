// Command humanengine offers explicit migration previews; production startup is unchanged.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/killerprojecte/HumanEngine/backend/internal/httpapi"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/pinnedhop"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--healthcheck" {
		if !runtimeReady("http://127.0.0.1:3000", os.Getenv("HUMANENGINE_ADMIN_TOKEN")) {
			os.Exit(1)
		}
		return
	}
	if child, err := pinnedhop.RunResolverChild(os.Args[1:]); child {
		if err != nil {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() (result error) {
	database := flag.String("database", "data/humanengine.sqlite", "existing installation database")
	address := flag.String("listen", "127.0.0.1:3001", "HTTP listen address")
	var writable bool
	flag.BoolVar(&writable, "runtime", false, "run the writable Go backend")
	flag.BoolVar(&writable, "runtime-preview", false, "alias for --runtime")
	runtimeConfig := runtimeFlags(flag.CommandLine)
	preview := flag.Bool("read-only-preview", false, "run the implemented query slice; not a production bot replacement")
	inspect := flag.Bool("inspect-builtins", false, "load distributed WASM artifacts and print their manifests without Node or a database")
	flag.Parse()
	if writable && (*preview || *inspect) {
		return errors.New("runtime_preview_mode_conflict")
	}
	if writable {
		if flag.NArg() != 0 {
			return errors.New("runtime_preview_unexpected_arguments")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runRuntimePreview(ctx, *database, *address, *runtimeConfig, os.Stdout, os.Stderr)
	}
	if *inspect {
		return inspectBuiltins()
	}
	if !*preview {
		return fmt.Errorf("choose --runtime for the writable Go backend or --read-only-preview for a test copy")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logs := observability.New(os.Stdout, os.Stderr)
	defer func() { result = errors.Join(result, logs.Close(context.Background())) }()
	app, err := httpapi.Open(ctx, *database, os.Getenv("HUMANENGINE_ADMIN_TOKEN"), logs)
	if err != nil {
		return err
	}
	defer app.Close()
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: app, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	_ = logs.Emit(observability.Event{Level: "info", Module: "server", Code: "server.listening", Diagnostic: &observability.Diagnostic{Summary: "Read-only preview listening", Operation: "server.listen", Status: "completed"}, Fields: map[string]any{"address": listener.Addr().String()}})
	select {
	case <-ctx.Done():
		return server.Shutdown(context.Background())
	case err := <-done:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func inspectBuiltins() error {
	ids := plugins.BundledArtifactIDs()
	if len(ids) == 0 {
		return json.NewEncoder(os.Stdout).Encode([]json.RawMessage{})
	}
	ctx := context.Background()
	host, err := plugins.NewWASMHost(ctx)
	if err != nil {
		return err
	}
	defer host.Close(ctx)
	manifests := []json.RawMessage{}
	for _, id := range ids {
		artifact, err := plugins.BuiltinArtifact(id)
		if err != nil {
			return err
		}
		if err = host.Enable(ctx, id, artifact); err != nil {
			return err
		}
		output, err := host.Call(ctx, id, []byte(`{"operation":"manifest"}`))
		if err != nil {
			return err
		}
		manifests = append(manifests, json.RawMessage(output))
		if err = host.Disable(ctx, id); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(manifests)
}
