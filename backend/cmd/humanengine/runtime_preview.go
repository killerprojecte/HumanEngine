package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/killerprojecte/HumanEngine/backend/internal/app"
	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsdate"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability/logdelivery"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/storage"
	"github.com/killerprojecte/HumanEngine/backend/internal/topiccollation"
	"github.com/killerprojecte/HumanEngine/backend/internal/vectorasset"
	"github.com/mattn/go-sqlite3"
)

type runtimeConfig struct {
	authority, vector, images, node, pluginRoot, packagedPluginRoot, timezone, locale, uiRoot string
}

func runtimeFlags(flags *flag.FlagSet) *runtimeConfig {
	c := &runtimeConfig{}
	flags.StringVar(&c.authority, "authority", "", "independent authority directory for runtime preview")
	flags.StringVar(&c.vector, "vector-extension", "", "absolute pinned sqlite-vec path; empty uses bundled_sqlite_vec")
	flags.StringVar(&c.images, "image-library", "", "absolute pinned libvips library path for runtime preview")
	flags.StringVar(&c.node, "node", "node", "Node executable for lazy V1 plugin workers")
	flags.StringVar(&c.pluginRoot, "plugin-root", "", "existing local plugin directory for runtime preview")
	flags.StringVar(&c.packagedPluginRoot, "packaged-plugin-root", "", "read-only directory of image-supplied V2 plugin packages")
	flags.StringVar(&c.timezone, "source-timezone", "UTC", "source installation IANA timezone")
	flags.StringVar(&c.locale, "locale", "en-US", "native source collation locale")
	flags.StringVar(&c.uiRoot, "ui-root", "", "static Nuxt output directory for the same-origin preview")
	return c
}

// runRuntimePreview only owns launch resources. The application owns every
// producer, request admission barrier, durable store and their drain ordering.
func runRuntimePreview(ctx context.Context, database, address string, config runtimeConfig, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Reserve the socket before any writable installation enrollment.
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return errors.New("runtime_preview_listen_failed")
	}
	defer listener.Close()
	var ui *previewUI
	if config.uiRoot != "" {
		ui, err = openPreviewUI(config.uiRoot)
		if err != nil {
			return err
		}
		defer ui.root.Close()
	}
	options, err := config.preflight(ctx, database)
	if err != nil {
		return err
	}
	if stdout != os.Stdout {
		options.LogRegistry = logdelivery.NewRegistry(stdout)
	}
	// Raw plugin stderr is deliberately not forwarded: it may contain credentials.
	options.Diagnostics = io.Discard
	options.AdminToken = os.Getenv("HUMANENGINE_ADMIN_TOKEN")
	options.SecureCookies = os.Getenv("HUMANENGINE_SECURE_COOKIES") == "true"
	application, err := app.Open(ctx, options)
	if err != nil {
		// Open may return a partial owner after unsuccessful physical drain. Never
		// substitute a database Close, and never use the cancelled startup context.
		failure := runtimeOpenFailure(err)
		if application != nil {
			return errors.Join(failure, application.ShutdownAndFlush(context.Background()))
		}
		return failure
	}
	logs := application.Logger()
	var handler http.Handler = application
	if ui != nil {
		handler = ui.handler(application)
	}
	server := &http.Server{Handler: handler}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	_ = logs.Emit(observability.Event{Level: "info", Module: "server", Code: "server.listening", Message: "Go backend ready", Fields: map[string]any{"address": listener.Addr().String(), "gomaxprocs": runtime.GOMAXPROCS(0)}})
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-done:
	}
	// HTTP shutdown and the application's producer/request drain must begin
	// together. The signal context must not cancel accepted request draining.
	// No deadline or forced DB close turns an unfinished drain into success.
	httpDone := make(chan error, 1)
	go func() { httpDone <- server.Shutdown(context.Background()) }()
	drainErr := application.ShutdownAndFlush(context.Background())
	httpErr := <-httpDone
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	if serveErr != nil {
		serveErr = errors.New("runtime_preview_serve_failed")
	}
	return errors.Join(serveErr, httpErr, drainErr)
}

// Report actionable startup codes without writing paths or native/SQL error
// details to the container log. Unknown failures keep the stable generic code.
func runtimeOpenFailure(err error) error {
	if errors.Is(err, app.ErrLegacyMediaRequiresMove) {
		return app.ErrLegacyMediaRequiresMove
	}
	if code := startupCode(err); code != "" {
		return fmt.Errorf("runtime_preview_open_failed: %s", code)
	}
	return errors.New("runtime_preview_open_failed")
}

func startupCode(err error) string {
	switch err.Error() {
	case "installation_writer_busy", "recovery_legacy_enrollment_required", "recovery_authority_missing",
		"recovery_authority_head_changed", "recovery_quarantined_or_unsupported", "secret_security_schema_unsupported",
		"packaged_plugin_directory_unreadable", "packaged_plugin_manifest_invalid":
		return err.Error()
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, cause := range wrapped.Unwrap() {
			if code := startupCode(cause); code != "" {
				return code
			}
		}
	case interface{ Unwrap() error }:
		if cause := wrapped.Unwrap(); cause != nil {
			return startupCode(cause)
		}
	}
	return ""
}

// Validate native dependencies without touching the installation. The actual
// app.Open performs enrollment and its own recovery checks; it reuses the
// actual verified image codec prepared here.
func (c runtimeConfig) preflight(ctx context.Context, database string) (app.Options, error) {
	fail := func(code string) (app.Options, error) { return app.Options{}, errors.New(code) }
	if database == "" || database == ":memory:" {
		return fail("runtime_preview_file_database_required")
	}
	db, err := filepath.Abs(database)
	if err != nil {
		return fail("runtime_preview_database_invalid")
	}
	authority, err := recovery.AuthorityPath(db, c.authority)
	if err != nil {
		return fail("runtime_preview_authority_invalid")
	}
	if err = storage.RequireFTS5(); err != nil {
		return fail("runtime_preview_fts5_required")
	}
	if _, err = jsdate.New(c.timezone); err != nil {
		return fail("runtime_preview_timezone_invalid")
	}
	collator, err := topiccollation.New(c.locale)
	if err != nil {
		return fail("runtime_preview_native_icu_required")
	}
	if err = collator.Close(); err != nil {
		return fail("runtime_preview_native_icu_close_failed")
	}
	if !filepath.IsAbs(c.images) {
		return fail("runtime_preview_image_library_required")
	}
	options, err := (app.Options{ImageLibrary: c.images}).PrepareImageLibrary()
	if err != nil {
		return fail("runtime_preview_image_library_invalid")
	}
	node, err := exec.LookPath(c.node)
	if err != nil {
		return fail("runtime_preview_node_required")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		return fail("runtime_preview_node_invalid")
	}
	// Do not spawn Node to probe it. With no enabled V1 plugin there must be no
	// Node process. The concrete V1 owner validates the worker when enabled.
	if c.pluginRoot == "" {
		return fail("runtime_preview_plugin_root_required")
	}
	root, err := filepath.Abs(c.pluginRoot)
	if err != nil {
		return fail("runtime_preview_plugin_root_invalid")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return fail("runtime_preview_plugin_root_invalid")
	}
	if err = checkRuntimeVector(ctx, c.vector); err != nil {
		return fail("runtime_preview_sqlite_vec_invalid")
	}
	options.Builtins, err = previewBuiltins()
	if err != nil {
		return app.Options{}, err
	}
	options.Installation = installation.Options{Database: db, AuthorityDirectory: authority, VectorExtension: c.vector, SourceTimezone: c.timezone}
	options.Locale, options.Node, options.PluginRoot = c.locale, node, root
	options.PackagedPluginRoot = c.packagedPluginRoot
	return options, nil
}

func checkRuntimeVector(ctx context.Context, path string) error {
	if path == "" {
		asset, err := vectorasset.Extract()
		if err != nil {
			return err
		}
		return errors.Join(asset.Use(func(p string) error { return checkRuntimeVector(ctx, p) }), asset.Close())
	}
	if !filepath.IsAbs(path) {
		return errors.New("absolute_vector_path_required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) != vectorasset.BinarySize || fmt.Sprintf("%x", sha256.Sum256(data)) != vectorasset.SHA256 {
		return errors.New("vector_integrity_failed")
	}
	// A private in-memory connection verifies the real native extension ABI.
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	connection, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	err = connection.Raw(func(raw any) error {
		conn, ok := raw.(*sqlite3.SQLiteConn)
		if !ok {
			return errors.New("sqlite_driver_invalid")
		}
		return conn.LoadExtension(path, "sqlite3_vec_init")
	})
	if err != nil {
		return err
	}
	var version string
	if err = connection.QueryRowContext(ctx, "SELECT vec_version()").Scan(&version); err != nil {
		return err
	}
	if version != "v"+vectorasset.Version && version != vectorasset.Version {
		return errors.New("vector_version_invalid")
	}
	return nil
}
