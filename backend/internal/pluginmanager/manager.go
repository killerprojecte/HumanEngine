package pluginmanager

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/credentials"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/pluginconfig"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
	"github.com/killerprojecte/HumanEngine/backend/internal/quiescence"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/toolresults"
)

type item struct {
	admissionGate    sync.Mutex
	builtin          bool
	manifest         *jsjson.Object
	artifact         func() ([]byte, error)
	factory          BuiltinRuntimeFactory
	policy           BuiltinPolicy
	path             string
	enabled, desired bool
	revision         uint64
	ctx              context.Context
	cancel           context.CancelFunc
	tail             chan struct{}
	cleanups         []func()
	physicalCleanups []func(context.Context) error
	pages            []any
	actions          map[string]func(context.Context, *jsjson.Object) (any, error)
	failure          string
	requestID        string
}

type Manager struct {
	credentials *credentials.Store
	wasm        *plugins.WASMHost
	logs        observability.Emitter
	life        context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	main        *sql.DB
	authority   *recovery.Authority
	runtime     *botruntime.Runtime
	diagnostics io.Writer
	root        string
	items       map[string]*item
	order       []string
	cache       *toolresults.Cache
	removeCache func()
	work        quiescence.Group
	closed      bool
	closeOnce   sync.Once
	closeDone   chan struct{}
	closeErr    error
}

// New constructs the pure V2 WASM plugin manager.
func New(main *sql.DB, a *recovery.Authority, runtime *botruntime.Runtime, root string, diagnostics io.Writer, logs ...observability.Emitter) (*Manager, error) {
	if main == nil || a == nil || runtime == nil {
		return nil, errors.New("plugin_manager_dependencies_required")
	}
	if root != "" {
		var err error
		root, err = filepath.Abs(root)
		if err != nil {
			return nil, err
		}
	}
	life, cancel := context.WithCancel(context.Background())
	m := &Manager{
		life:        life,
		cancel:      cancel,
		main:        main,
		authority:   a,
		runtime:     runtime,
		root:        root,
		diagnostics: diagnostics,
		items:       map[string]*item{},
		cache:       toolresults.New(toolresults.Config{}),
		closeDone:   make(chan struct{}),
	}
	if len(logs) > 0 {
		m.logs = logs[0]
	}
	m.removeCache = runtime.AddExtension(m.cacheExtension())
	return m, nil
}

func (m *Manager) OwnedBy(main *sql.DB, a *recovery.Authority) bool {
	return m != nil && m.main == main && m.authority == a
}

func prop(o *jsjson.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}
func text(o *jsjson.Object, key string) string { v, _ := prop(o, key).(string); return v }
func schema(i *item) *jsjson.Object {
	v, _ := prop(i.manifest, "configSchema").(*jsjson.Object)
	return v
}
func clone(o *jsjson.Object) *jsjson.Object {
	raw, _ := jsjson.Stringify(o)
	v, _ := jsjson.Parse(raw)
	return v.(*jsjson.Object)
}
func validID(id string) bool {
	if id == "" {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
func (m *Manager) require(id string) (*item, error) {
	i := m.items[id]
	if i == nil {
		return nil, errors.New("plugin_not_found")
	}
	return i, nil
}
func (m *Manager) admission() (func(), error) {
	done, ok := m.work.Start()
	if !ok {
		return nil, errors.New("plugin_manager_closed")
	}
	return done, nil
}
func reserve(i *item) (<-chan struct{}, func()) {
	previous := i.tail
	next := make(chan struct{})
	i.tail = next
	return previous, func() { close(next) }
}

func (m *Manager) inspect(ctx context.Context, _ string, i *item, operation string, incoming, previous *jsjson.Object, requestID string) (plugins.Inspection, error) {
	return inspectBuiltinPolicy(ctx, i, i.policy, operation, incoming, previous, requestID)
}

func (m *Manager) List(ctx context.Context) ([]any, error) {
	done, err := m.admission()
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, ownerStop := lifetime(ctx, m.life)
	defer ownerStop()
	m.mu.Lock()
	ids := append([]string{}, m.order...)
	m.mu.Unlock()
	out := []any{}
	for _, id := range ids {
		m.mu.Lock()
		i := m.items[id]
		m.mu.Unlock()
		inspected, err := m.inspect(ctx, id, i, "secrets", new(jsjson.Object), new(jsjson.Object), "")
		if err != nil {
			return nil, err
		}
		flags, err := jsjson.Parse(string(inspected.ConfiguredSecrets))
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		entry := clone(i.manifest)
		_ = entry.Set("apiVersion", float64(2))
		_ = entry.Set("configSchema", pluginconfig.PublicSchema(schema(i)))
		_ = entry.Set("builtin", i.builtin)
		_ = entry.Set("enabled", i.enabled)
		_ = entry.Set("configuredSecrets", flags)
		pages := []any{}
		for _, page := range i.pages {
			pages = append(pages, clone(page.(*jsjson.Object)))
		}
		_ = entry.Set("pages", pages)
		if i.failure != "" {
			_ = entry.Set("error", i.failure)
			_ = entry.Set("errorRequestId", i.requestID)
		}
		m.mu.Unlock()
		out = append(out, entry)
	}
	return out, nil
}

func (m *Manager) Config(ctx context.Context, id string) (any, error) {
	done, err := m.admission()
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, ownerStop := lifetime(ctx, m.life)
	defer ownerStop()
	m.mu.Lock()
	i, err := m.require(id)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	value, err := m.readConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	safe, _ := pluginconfig.Redact(value, schema(i))
	return safe, nil
}

func (m *Manager) Configure(ctx context.Context, id string, input *jsjson.Object, requestID string) (any, error) {
	done, err := m.admission()
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, ownerStop := lifetime(ctx, m.life)
	defer ownerStop()
	m.mu.Lock()
	i, err := m.require(id)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	i.admissionGate.Lock()
	gateHeld := true
	releaseGate := func() {
		if gateHeld {
			gateHeld = false
			i.admissionGate.Unlock()
		}
	}
	defer releaseGate()
	input = clone(input)
	previous, err := m.readConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	operation, err := m.beginConfiguration(ctx, id, i, input, previous, requestID)
	if err != nil {
		return nil, err
	}
	defer operation.close()
	m.mu.Lock()
	i.revision++
	revision := i.revision
	i.cancel()
	prior, finish := reserve(i)
	m.mu.Unlock()
	releaseGate()
	select {
	case <-prior:
		defer func() { operation.close(); finish() }()
	case <-ctx.Done():
		operation.close()
		childDone, _ := m.work.Child()
		go func() {
			if childDone != nil {
				defer childDone()
			}
			<-prior
			finish()
		}()
		return nil, ctx.Err()
	}
	previous, err = m.readConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	err = operation.validate(previous)
	if err == nil {
		var value any
		value, err = operation.prepare()
		if err == nil {
			err = m.writeBuiltinConfiguration(ctx, id, value.(*jsjson.Object), previous, operation.builtinPolicy)
		}
	}
	if err != nil {
		var configuration *ConfigurationError
		if errors.As(err, &configuration) {
			return nil, err
		}
		_ = m.cleanup(id, i)
		m.mu.Lock()
		i.desired = false
		m.mu.Unlock()
		_ = m.writeEnabled(context.Background(), id, false)
		return nil, m.failure(i, err, requestID, "plugin.configure", "persist_configuration")
	}
	if err = m.cleanup(id, i); err != nil {
		return nil, err
	}
	i.admissionGate.Lock()
	gateHeld = true
	m.mu.Lock()
	restart := i.desired && i.revision == revision
	m.mu.Unlock()
	if restart {
		if err = m.startWithSession(ctx, id, i, revision, requestID, releaseGate); err != nil {
			return nil, err
		}
	} else {
		operation.close()
		releaseGate()
	}
	releaseGate()
	value, err := m.readConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	safe, _ := pluginconfig.Redact(value, schema(i))
	return safe, nil
}

func (m *Manager) Enable(ctx context.Context, id, requestID string) error {
	done, err := m.admission()
	if err != nil {
		return err
	}
	defer done()
	ctx, ownerStop := lifetime(ctx, m.life)
	defer ownerStop()
	m.mu.Lock()
	i, err := m.require(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	i.admissionGate.Lock()
	m.mu.Lock()
	revision := i.revision
	i.desired = true
	prior, finish := reserve(i)
	m.mu.Unlock()
	i.admissionGate.Unlock()
	defer finish()
	select {
	case <-prior:
	default:
		m.logEnablePhase(id, requestID, "wait_previous", "started", 0)
		queuedAt := time.Now()
		<-prior
		m.logEnablePhase(id, requestID, "wait_previous", "completed", time.Since(queuedAt))
	}
	m.mu.Lock()
	isCurrent := i.desired && i.revision == revision
	enabled := i.enabled
	m.mu.Unlock()
	if !isCurrent {
		return NewStartupError("plugin_disabled", nil)
	}
	if enabled {
		return nil
	}
	i.admissionGate.Lock()
	var once sync.Once
	release := func() { once.Do(i.admissionGate.Unlock) }
	defer release()
	m.mu.Lock()
	valid := i.desired && i.revision == revision
	m.mu.Unlock()
	if !valid {
		return NewStartupError("plugin_disabled", nil)
	}
	return m.startWithSession(ctx, id, i, revision, requestID, release)
}

func (m *Manager) Disable(ctx context.Context, id, requestID string) error {
	done, err := m.admission()
	if err != nil {
		return err
	}
	defer done()
	ctx, ownerStop := lifetime(ctx, m.life)
	defer ownerStop()
	err = m.disable(ctx, id, true, requestID)
	if err == nil {
		m.log("info", id, "plugin_disabled", requestID, "plugin.disable", "cleanup")
	}
	return err
}

func (m *Manager) disable(ctx context.Context, id string, persist bool, requestID string) error {
	m.mu.Lock()
	i, err := m.require(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	i.admissionGate.Lock()
	m.mu.Lock()
	i.desired = false
	i.revision++
	i.cancel()
	i.enabled = false
	prior, finish := reserve(i)
	m.mu.Unlock()
	i.admissionGate.Unlock()
	defer finish()
	if persist {
		m.log("info", id, "plugin_disabling", requestID, "plugin.disable", "persist_disabled")
		err = m.writeEnabled(ctx, id, false)
		m.log("info", id, "plugin_draining", requestID, "plugin.disable", "retire_previous")
	}
	<-prior
	return errors.Join(err, m.cleanup(id, i))
}

func (m *Manager) failure(i *item, err error, requestID, operation, phase string) error {
	var config *ConfigurationError
	var failure *StartupError
	original := err
	if errors.As(err, &config) {
		config.RequestID = requestID
	} else if !errors.As(err, &failure) {
		code := "plugin_setup_failed"
		switch {
		case errors.Is(err, botruntime.ErrAdapterIDInUse):
			code = "adapter_id_in_use"
		case errors.Is(err, errPluginProfileUnsupported):
			code = profileUnsupportedCode
		}
		failure = NewStartupErrorWithCause(code, nil, original)
		failure.RequestID = requestID
		err = failure
	} else {
		failure.RequestID = requestID
	}
	root := observability.Classify(err.Error(), original)
	if failure != nil && failure.SystemCode == "" {
		failure.SystemCode = root.SystemCode
	}
	m.mu.Lock()
	i.failure = err.Error()
	i.requestID = requestID
	i.desired = false
	m.mu.Unlock()
	if m.logs != nil {
		id := text(i.manifest, "id")
		root.Detail = startupDiagnosticDetail(original)
		d := &observability.Diagnostic{Summary: "Plugin operation failed", Operation: operation, Status: "failed", Failure: root}
		if failure != nil {
			d.Failure.SystemCode, d.Failure.HTTPStatus = failure.SystemCode, failure.HTTPStatus
		}
		if m.logs.Emit(observability.Event{Level: "error", Module: "plugin:" + id, Code: err.Error(), RequestID: requestID, Stage: phase, Diagnostic: d, Fields: map[string]any{"phase": phase, "pluginId": id}}) == nil {
			if config != nil {
				config.reported = true
			} else if failure != nil {
				failure.reported = true
			}
		}
	}
	return err
}

func (m *Manager) cleanup(id string, i *item) error {
	m.mu.Lock()
	i.enabled = false
	i.cancel()
	cleanups := i.cleanups
	physicalCleanups := append([]func(context.Context) error(nil), i.physicalCleanups...)
	i.cleanups = nil
	i.pages = []any{}
	i.actions = map[string]func(context.Context, *jsjson.Object) (any, error){}
	m.mu.Unlock()
	m.cache.InvalidatePlugin(id)
	for index := len(cleanups) - 1; index >= 0; index-- {
		cleanups[index]()
	}
	var drainErr error
	for index := len(physicalCleanups) - 1; index >= 0; index-- {
		drainErr = errors.Join(drainErr, physicalCleanups[index](context.Background()))
	}
	if drainErr != nil {
		return drainErr
	}
	m.mu.Lock()
	i.physicalCleanups = nil
	m.mu.Unlock()
	if m.wasm != nil {
		return m.wasm.Disable(context.Background(), id)
	}
	return nil
}

func (m *Manager) start(ctx context.Context, id string, i *item, revision uint64, requestID string) error {
	return m.startWithSession(ctx, id, i, revision, requestID, nil)
}

func (m *Manager) startWithSession(ctx context.Context, id string, i *item, revision uint64, requestID string, admitted func()) (err error) {
	startedAt := time.Now()
	phase := "read_config"
	m.log("info", id, "plugin_starting", requestID, "plugin.enable", phase)
	at := startedAt
	advance := func(next string) {
		now := time.Now()
		if elapsed := now.Sub(at); elapsed >= 100*time.Millisecond {
			m.logEnablePhase(id, requestID, phase, "completed", elapsed)
		}
		phase, at = next, now
		m.logEnablePhase(id, requestID, phase, "started", 0)
	}
	m.mu.Lock()
	life, cancel := context.WithCancel(context.Background())
	i.ctx = life
	i.cancel = cancel
	i.failure = ""
	i.requestID = ""
	m.mu.Unlock()
	defer func() {
		if err != nil {
			_ = m.cleanup(id, i)
			m.mu.Lock()
			isCurrent := i.revision == revision && i.desired
			m.mu.Unlock()
			if isCurrent {
				if !errors.Is(err, errPluginProfileUnsupported) {
					_ = m.writeEnabled(context.Background(), id, false)
				}
				err = m.failure(i, err, requestID, "plugin.enable", phase)
			} else {
				failure := NewStartupError("plugin_disabled", nil)
				failure.RequestID = requestID
				err = failure
			}
		}
	}()
	config, err := m.readConfig(ctx, id)
	if err != nil {
		return err
	}
	raw, err := jsjson.Marshal(config)
	if err != nil {
		return err
	}
	load, cancelLoad := context.WithCancel(ctx)
	stop := context.AfterFunc(life, cancelLoad)
	defer stop()
	defer cancelLoad()
	if life.Err() != nil {
		cancelLoad()
	}
	if admitted != nil {
		admitted()
	}
	if err = m.startBuiltin(load, id, i, revision, raw, advance); err != nil {
		return err
	}
	advance("persist_enabled")
	m.mu.Lock()
	if !i.desired || i.revision != revision || life.Err() != nil {
		m.mu.Unlock()
		return NewStartupError("plugin_disabled", nil)
	}
	err = m.writeEnabled(ctx, id, true)
	if err == nil {
		i.enabled = true
	}
	m.mu.Unlock()
	if err == nil {
		m.logEnablePhase(id, requestID, "persist_enabled", "completed", time.Since(at))
		m.logEnablePhase(id, requestID, "ready", "completed", time.Since(startedAt))
	}
	return err
}

func (m *Manager) Action(ctx context.Context, id, name string, input *jsjson.Object) (any, error) {
	done, err := m.admission()
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, ownerStop := lifetime(ctx, m.life)
	defer ownerStop()
	m.mu.Lock()
	i, err := m.require(id)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	life := i.ctx
	handler := i.actions[name]
	enabled := i.enabled && life.Err() == nil
	m.mu.Unlock()
	if !enabled {
		return nil, NewStartupError("plugin_disabled", nil)
	}
	if handler == nil {
		return nil, errors.New("action_missing")
	}
	call, cancel := lifetime(ctx, life)
	defer cancel()
	return handler(call, input)
}

func (m *Manager) Close(ctx context.Context) error {
	m.closeOnce.Do(func() {
		m.work.Seal()
		m.cancel()
		m.mu.Lock()
		m.closed = true
		ids := append([]string{}, m.order...)
		for _, i := range m.items {
			i.cancel()
		}
		m.mu.Unlock()
		go func() {
			for _, id := range ids {
				m.closeErr = errors.Join(m.closeErr, m.disable(context.Background(), id, false, ""))
			}
			m.closeErr = errors.Join(m.closeErr, m.work.Wait(context.Background()))
			m.removeCache()
			m.closeErr = errors.Join(m.closeErr, m.cache.Dispose())
			close(m.closeDone)
		}()
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.closeDone:
		return m.closeErr
	}
}

func (m *Manager) log(level, id, code, requestID, operation, phase string) {
	if m.logs != nil {
		_ = m.logs.Emit(observability.Event{Level: level, Module: "plugin:" + id, Code: code, RequestID: requestID, Diagnostic: &observability.Diagnostic{Summary: code, Operation: operation}, Fields: map[string]any{"phase": phase, "pluginId": id}})
	}
}

func (m *Manager) logEnablePhase(id, requestID, phase, status string, duration time.Duration) {
	if m.logs == nil {
		return
	}
	code := "plugin_enable_phase"
	if phase == "ready" {
		code = "plugin_started"
	}
	_ = m.logs.Emit(observability.Event{
		Level: "info", Module: "plugin:" + id, Code: code, RequestID: requestID, Stage: phase,
		DurationMS: float64(duration) / float64(time.Millisecond),
		Diagnostic: &observability.Diagnostic{Summary: "Plugin enable: " + phase + " (" + status + ")", Operation: "plugin.enable", Status: status},
		Fields:     map[string]any{"phase": phase, "pluginId": id},
	})
}
