package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/killerprojecte/HumanEngine/backend/internal/contextuallearning"
	"github.com/killerprojecte/HumanEngine/backend/internal/mediatasks"
	"net/http"
	"strings"
	"time"

	"github.com/killerprojecte/HumanEngine/backend/internal/botruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/contract"
	"github.com/killerprojecte/HumanEngine/backend/internal/experienceservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/httpapi"
	"github.com/killerprojecte/HumanEngine/backend/internal/installation"
	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	"github.com/killerprojecte/HumanEngine/backend/internal/learningowner"
	"github.com/killerprojecte/HumanEngine/backend/internal/learningruntime"
	"github.com/killerprojecte/HumanEngine/backend/internal/memeengine"
	"github.com/killerprojecte/HumanEngine/backend/internal/memoryservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/messagerelations"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelcalls"
	"github.com/killerprojecte/HumanEngine/backend/internal/observabilitystore"
	"github.com/killerprojecte/HumanEngine/backend/internal/modelservice"
	"github.com/killerprojecte/HumanEngine/backend/internal/observability"
	"github.com/killerprojecte/HumanEngine/backend/internal/pluginmanager"
	"github.com/killerprojecte/HumanEngine/backend/internal/plugins"
	"github.com/killerprojecte/HumanEngine/backend/internal/proactiveowner"
	"github.com/killerprojecte/HumanEngine/backend/internal/providertransport"
	"github.com/killerprojecte/HumanEngine/backend/internal/quiescence"
	"github.com/killerprojecte/HumanEngine/backend/internal/recovery"
	"github.com/killerprojecte/HumanEngine/backend/internal/replytrace"
	"github.com/killerprojecte/HumanEngine/backend/internal/reranker"
	"github.com/killerprojecte/HumanEngine/backend/internal/scenestore"
	"github.com/killerprojecte/HumanEngine/backend/internal/socialstate"
	"github.com/killerprojecte/HumanEngine/backend/internal/scheduler"
	"github.com/killerprojecte/HumanEngine/backend/internal/settingsstore"
	"github.com/killerprojecte/HumanEngine/backend/internal/topiccollation"
	"github.com/killerprojecte/HumanEngine/backend/internal/usageview"
	"github.com/killerprojecte/HumanEngine/backend/internal/workingset"
)

// Application owns the safe native graph. Unsupported media fetch/history,
// exposure domains and builtins are recorded in SCOPE.md, not replaced by stubs.
// Consumers use Application as HTTP handler, never bypass its admission barrier.
type Application struct {
	StateExposures      *stateExposureOwners
	IdentityExposure    *memoryservice.IdentityExposure
	MemoryExposure      *memoryservice.ModelMemoryExposure
	RelationExposure    *memoryservice.RelationExposure
	KnowledgeExposure   *memoryservice.KnowledgeExposure
	WorkspaceSelections *memoryservice.WorkspaceSelectionTracker
	EpisodeExposure     *memoryservice.StateExposure
	WorkingSetExposure  *memoryservice.StateExposure
	Contextual          *contextuallearning.Proposals
	MediaTasks          *mediatasks.Owner
	Experience          *experienceservice.Service
	ExperienceHints     *experienceservice.RuntimeHints
	ExperienceBinding   *experienceservice.RuntimeBinding
	experienceHTTPList  *experienceservice.HTTPListLifecycle
	Reranker            *reranker.Store
	Social              *socialstate.Store
	EventStore          *observabilitystore.Store
	MessageRelations    *messagerelations.Store
	SocialBinding       *socialRuntimeBinding
	Engine              *memeengine.Service
	HTTP                *httpapi.Server
	Plugins             *pluginmanager.Manager
	WASM                *plugins.WASMHost
	Diagnostics         *Diagnostics
	SemanticExposure    *memoryservice.SemanticExposure
	Semantic            *memoryservice.SemanticRuntime
	Learning            *learningowner.Runtime
	Maintenance         *workingset.Maintenance
	proactive           *proactiveowner.Owner
	models              *providertransport.NativeModels
	usageRetention      *usageview.Retention
	readPublisher       *recovery.ReadPublisher
	replyTraces         *replytrace.Store
	requests            quiescence.Group
	releaseInstallation func() error
	options             Options
	shutdownGate        chan struct{}
	finalized           bool
	finalErr            error
	producersDrained    bool
	logsFinalized       bool
	loggingClose        *applicationLogClose
}

func assemble(ctx context.Context, owners Owners, options Options, collator *topiccollation.Collator, release func() error) (app *Application, err error) {
	app = &Application{options: options, releaseInstallation: release, shutdownGate: make(chan struct{}, 1)}
	defer func() {
		if err != nil {
			// If physical termination cannot be established, return the partial owner
			// alongside the error. The caller can retry Shutdown; never close its DB early.
			closeErr := app.Shutdown(context.Background())
			err = errors.Join(err, closeErr)
			// A completed logging health failure still permits database cleanup. Never
			// return an already finalized owner merely because its health is degraded.
			if app.finalized {
				app = nil
			}
		}
	}()
	config, err := readConfiguration(ctx, owners.Main, owners.Authority)
	if err != nil {
		return app, err
	}
	sched := scheduler.NewModelScheduler()
	if err = sched.Configure(config.settings["modelConcurrency"].(float64), config.settings["modelCallsPerMinute"].(float64)); err != nil {
		return app, err
	}
	client := &providertransport.Client{HTTP: options.HTTP, Credentials: providertransport.StoredCredentials{Store: owners.Credentials, LookupEnv: options.LookupEnv}, Budgets: owners.Budgets, Images: providertransport.NativeImageSerializer{Compressor: owners.Codec}, Counter: options.Counter}
	if config.settings["budgetExperimentEnabled"] == true {
		cap := int(config.settings["budgetMaxOutputTokens"].(float64))
		client.MaxOutputTokens = &cap
	}
	modelOptions := modelservice.Options{Scheduler: sched, Observe: app.observeModel}
	app.models, err = modelConfiguration(config.models, client, modelOptions)
	if err != nil {
		return app, err
	}
	app.Diagnostics, err = NewDiagnostics(ctx, owners, options)
	if err != nil {
		return app, err
	}
	app.models.Diagnostics = app.Diagnostics.Store
	buildModelRouter := func(models, settings map[string]any) (*providertransport.NativeModels, error) {
		nextClient := *client
		nextClient.MaxOutputTokens = nil
		if settings["budgetExperimentEnabled"] == true {
			cap := int(settings["budgetMaxOutputTokens"].(float64))
			nextClient.MaxOutputTokens = &cap
		}
		next, e := modelConfiguration(models, &nextClient, modelOptions)
		if e != nil {
			return nil, e
		}
		next.Client.Credentials = providertransport.StoredCredentials{Store: owners.Credentials, LookupEnv: options.LookupEnv, Reader: app.readPublisher}
		next.Client.Budgets = modelBudgetRead{owners.Budgets, owners.Authority, app.readPublisher}
		next.Diagnostics = app.models.Diagnostics
		next.Calls = app.models.Calls
		next.Usage = app.models.Usage
		return next, nil
	}
	app.models.Router = func(call context.Context) (*providertransport.NativeModels, error) {
		latest, e := readConfigurationSnapshot(call, owners.Main, owners.Authority, app.readPublisher)
		if e != nil {
			return nil, e
		}
		return buildModelRouter(latest.models, latest.settings)
	}
	embeddingRouter := func(_ context.Context, pinned *jsjson.Object, settings map[string]any) (*providertransport.NativeModels, error) {
		raw, err := jsjson.Marshal(pinned)
		if err != nil {
			return nil, err
		}
		schemas, err := contract.SharedSchemas()
		if err != nil {
			return nil, err
		}
		models, err := schemas.Parse("ModelConfig", raw)
		if err != nil {
			return nil, err
		}
		return buildModelRouter(models, settings)
	}

	calls := modelcalls.New(owners.Main)
	app.models.Calls = calls
	usage := usageview.NewWriter(owners.Main)
	app.models.Usage = usage
	app.EventStore, err = observabilitystore.Open(ctx, owners.Main)
	if err != nil {
		return app, err
	}
	app.MessageRelations, err = messagerelations.Open(ctx, owners.Main)
	if err != nil {
		return app, err
	}
	app.replyTraces, err = replytrace.OpenManaged(ctx, owners.Main, func() { app.usageRetention.Request() })
	if err != nil {
		return app, err
	}
	app.usageRetention = usage.StartRetention(calls.PruneBatch, func(err error) {
		app.emitEvent(observability.Event{Level: "warn", Module: "models", Code: "usage.maintenance_failed", Diagnostic: observability.Failed("Usage maintenance failed", "usage.maintenance", "usage.maintenance_failed", err)})
	}, app.replyTraces.PruneBatch, app.EventStore.PruneBatch, app.MessageRelations.PruneBatch)
	// The concrete recall owners are installed below before ingress starts.
	// Apply Experience, then memory, in the existing root writer. NewRuntime
	// appends Meme, then habits; memory flushes its projection only after commit.
	runtimeAuthority := owners.RuntimeAuthority.AppendRecallPreparation(func(ctx context.Context, ws *recovery.WriteSession, reads botruntime.ReadAuthority, scene botruntime.Scene, id string) (func() error, error) {
		if app.Experience == nil {
			return nil, errors.New("experience_owner_not_installed")
		}
		return app.Experience.RuntimeRecallPreparation()(ctx, ws, reads, scene, id)
	}).AppendRecallPreparation(app.socialRecallPreparation()).AppendRecallPreparation(func(ctx context.Context, ws *recovery.WriteSession, reads botruntime.ReadAuthority, scene botruntime.Scene, id string) (func() error, error) {
		return app.Semantic.Memory.RuntimeRecallPreparation()(ctx, ws, reads, scene, id)
	}).WithRecallCompletion(func(ctx context.Context) error {
		return app.Semantic.Memory.CompleteRuntimeRecall(ctx)
	})
	app.readPublisher, err = recovery.NewReadPublisherWithInitializer(ctx, owners.Main, owners.Authority, installation.UsageReadInitializer(owners.Dates))
	if err != nil {
		return app, err
	}
	runtimeAuthority = runtimeAuthority.WithReadPublisher(app.readPublisher)
	app.Engine, err = memeengine.NewRuntime(owners.Main, owners.Authority, owners.Memes, owners.Habits, owners.Assertions, owners.Sources, owners.Codec, app.models, runtimeAuthority, runtimeSettings(config.settings), owners.Dates, owners.Compare, botruntime.Extension{}, app.readPublisher)
	if err != nil {
		return app, err
	}

	// Managed and native inline sources share the scene-bound runtime owner.
	app.Engine.Runtime.Observe(app.observeRuntime)
	app.composeRules(owners)
	app.composeHabitFeedback(owners)
	memory, err := app.composeMemory(ctx, owners, config.settings, collator)
	if err != nil {
		return app, err
	}
	app.Reranker, err = reranker.NewStore(owners.Main, owners.Authority, owners.Credentials, app.readPublisher, nil)
	if err != nil {
		return app, err
	}
	app.Semantic.Memory.SetReranker(app.Reranker)
	app.Social, err = socialstate.NewStore(owners.Main, owners.Authority, app.readPublisher)
	if err != nil {
		return app, err
	}
	app.SocialBinding = newSocialRuntimeBinding(app.Social, options.Logs)
	// Experience administration and its exact retained-message writer ports are
	// real owners. Model-facing tools still require the full exposure gate suite.
	experiencePorts, e := experienceservice.NativeRuntimePorts(app.Engine.Runtime, owners.Sources, owners.Compare)
	if e != nil {
		return app, e
	}
	app.Experience, e = experienceservice.New(ctx, owners.Main, owners.Authority, experiencePorts)
	if e != nil {
		return app, e
	}
	app.experienceHTTPList = app.Experience.StartHTTPListLifecycle(func(err error) {
		emit(options.Logs, observability.Event{Level: "warn", Module: "memory", Code: "experience_lifecycle_write_failed",
			Diagnostic: observability.Failed("Experience lifecycle update failed", "memory.experience.lifecycle", "experience_lifecycle_write_failed", err)})
	})
	app.ExperienceHints, e = experienceservice.NewRuntimeHints(app.Experience, owners.Sources, app.Engine.Runtime.PreviewMessage)
	if e != nil {
		return app, e
	}
	experienceExtension, binding, e := app.ExperienceHints.ComposeLifecycle(botruntime.Extension{PlannerContextData: app.experiencePlanner}, func(code string, _ error) {
		emit(options.Logs, observability.Event{Level: "info", Module: "memory", Code: code, Diagnostic: &observability.Diagnostic{Summary: code, Operation: "memory.maintenance"}})
	})
	if e != nil {
		return app, e
	}
	app.ExperienceBinding = binding
	// Scene pause is coordinated explicitly before RegisterScene, not twice.
	experienceExtension.SceneChanged = nil
	app.Engine.Runtime.AddExtension(experienceExtension)
	app.Engine.Runtime.AddExtension(app.socialExtension())
	app.MediaTasks = mediatasks.New()
	app.Engine.Runtime.AddExtension(app.mediaTaskExtension())
	app.Learning, err = learningowner.New(learningowner.Dependencies{ManagedSceneChanges: true, Main: owners.Main, ReadPublisher: app.readPublisher, Authority: owners.Authority, Assertions: owners.Assertions, Sources: owners.Sources, Memory: app.Semantic.Memory, Habits: owners.Habits, Models: app.models, Read: app.Engine.Read, Foreground: app.Engine.Runtime, Logs: options.Logs, Options: learningruntime.Options{Collator: collator}})
	if err != nil {
		return app, err
	}
	app.Contextual, err = app.Learning.Owner.NewContextual(owners.Compare)
	if err != nil {
		return app, err
	}
	app.Engine.Runtime.AddExtension(app.contextualExtension())
	app.SocialBinding.SetSettings(memory.snapshot)
	if err = app.composeModelMemory(owners, memory); err != nil {
		return app, err
	}
	if err = app.composeRelationExposure(owners); err != nil {
		return app, err
	}
	if err = app.composeStateMemory(owners); err != nil {
		return app, err
	}
	if err = app.composeKnowledgeMemory(owners); err != nil {
		return app, err
	}
	if err = app.composeIdentityMemory(owners); err != nil {
		return app, err
	}
	app.registerWorkspaceCapture()
	app.registerKnowledgeCapture()
	if err = app.composeHabitProposal(owners); err != nil {
		return app, err
	}
	app.registerContextualTool(memory)
	app.Engine.Runtime.AddExtension(app.experienceToolsExtension(memory.snapshot))
	if err = app.composeSemanticMemory(owners, memory); err != nil {
		return app, err
	}
	app.registerWorkspaceTools(memory.snapshot)
	app.registerStateMemoryTools(memory)
	app.registerRelationTool(memory)
	effects, err := NewNativeSettingsEffects(memory.projections, memory.workspace, app.Maintenance, app, app.Diagnostics, options.Logs)
	if err != nil {
		return app, err
	}
	effects.snapshot = memory.snapshot
	settingsRuntime, err := NewSettingsRuntime(app.Engine.Runtime, sched, effects)
	if err != nil {
		return app, err
	}
	app.Plugins, err = pluginmanager.New(owners.Main, owners.Authority, app.Engine.Runtime, options.PluginRoot, options.Diagnostics, options.Logs)
	if err != nil {
		return app, err
	}
	if err = app.Plugins.WithCredentials(owners.Credentials); err != nil {
		return app, err
	}
	app.WASM, err = plugins.NewWASMHost(ctx)
	if err != nil {
		return app, err
	}
	if err = app.Plugins.WithWASM(app.WASM); err != nil {
		return app, err
	}
	if err = app.bindBuiltins(ctx, owners, options.Builtins); err != nil {
		return app, err
	}
	app.HTTP, err = httpapi.NewWithMemoryAdministration(owners.Main, owners.Authority, owners.Habits, app.Experience, options.AdminToken, options.Logs)
	if err != nil {
		return app, err
	}
	app.HTTP.WithBrowserSessions(options.SecureCookies)
	for _, bind := range []func() error{
		func() error { return app.HTTP.WithProjectionPublisher(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryDelete(app.Semantic.Memory) },
		func() error { return app.HTTP.WithMemoryAdminRead(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryCommitmentRead(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryEpisodesRead(app.readPublisher) },
		func() error { return app.HTTP.WithMemorySemanticsRead(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryWorkingSetRead(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryWorkingSetPin(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryKnowledgeRead(app.readPublisher) },
		func() error { return app.HTTP.WithMemoryCreate(app.queueManualMemoryIndex) },
		func() error { return app.HTTP.WithMemes(app.Engine) },
		func() error { return app.HTTP.WithLearningAdmin(app.Learning.Coordinator, app.readPublisher) },
		func() error { return app.HTTP.WithEmbeddingIndexRead(app.Learning.Owner, app.readPublisher) },
		func() error {
			return app.HTTP.WithEmbeddingIndexActions(app.Learning.Owner, app.readPublisher, embeddingRouter)
		},
		func() error { return app.HTTP.WithBudgetAdmin(owners.Budgets, app.readPublisher, owners.Compare) },
		func() error { return app.HTTP.WithRetainedLogs(app.readPublisher) },
		func() error {
			if _, ok := options.Logs.(*observability.StoreLogger); !ok {
				return nil // Explicit raw loggers retain the unavailable status route.
			}
			return app.HTTP.WithLogStatus(app.readPublisher)
		},
		func() error { return app.HTTP.WithDiagnostics(app.Diagnostics, app.readPublisher) },
		func() error { return app.HTTP.WithModelCalls(calls, app.readPublisher) },
		func() error { return app.HTTP.WithReplyTraces(app.replyTraces) },
		func() error { return app.HTTP.WithV2ObservabilityAndRelations(app.EventStore, app.MessageRelations) },
		func() error { return app.HTTP.WithReranker(app.Reranker) },
		func() error { return app.HTTP.WithSocialState(app.Social) },
		func() error { return app.HTTP.WithProviderReads(app.models, app.readPublisher) },
		func() error {
			return app.HTTP.WithRuntimeStatus(app.Engine.Runtime, sched, app.readPublisher, owners.VectorVersion, time.Now())
		},
		func() error {
			return app.HTTP.WithUsage(&usageview.Store{Main: owners.Main, Dates: owners.Dates}, app.readPublisher)
		},
		func() error {
			return app.HTTP.WithConfiguration(owners.Credentials, &settingsstore.Store{Main: owners.Main, Authority: owners.Authority}, settingsRuntime)
		},
		func() error { return app.HTTP.WithModelProbe(app.modelProbe(owners, client, sched)) },
		func() error { return app.HTTP.WithPlugins(app.Plugins) },
		func() error {
			return app.HTTP.WithSceneConfiguration(&scenestore.Store{Main: owners.Main, Authority: owners.Authority}, app)
		},
	} {
		if err = bind(); err != nil {
			return app, err
		}
	}
	resolveAdapter := app.externalAdapterResolver(owners)
	if err = app.registerPackagedPlugins(options.PackagedPluginRoot, resolveAdapter); err != nil {
		return app, err
	}
	entries, err := localEntries(ctx, owners, options)
	if err != nil {
		return app, err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry, ".v2.json") {
			err = app.Plugins.RegisterExternalV2(entry, resolveAdapter)
		} else {
			err = errors.New("v1_plugin_unsupported_in_v2")
		}
		if err != nil {
			if ctx.Err() != nil {
				return app, ctx.Err()
			}
			emit(options.Logs, observability.Event{Level: "error", Module: "plugin", Code: "local_load_failed", Diagnostic: observability.Failed("Local plugin failed to load", "plugin.load", "plugin_import_failed", err), Fields: map[string]any{"phase": "import"}})
		}
	}
	// No ingress is enabled before every consumer and shutdown owner is installed.
	if err = app.restorePlugins(ctx, owners); err != nil {
		return app, err
	}
	if err = app.startProactive(); err != nil {
		return app, err
	}
	app.Maintenance.Start()
	app.emitEvent(observability.Event{Level: "info", Module: "app", Code: "app.safe_graph_started", Diagnostic: &observability.Diagnostic{Summary: "Application started", Operation: "app.start", Status: "completed"}})
	return app, nil
}
func (a *Application) LearningSettingsChanged(ctx context.Context) error {
	return a.Learning.SettingsChanged(ctx)
}
func (a *Application) ConfigureSemantic(ctx context.Context) error {
	return a.Semantic.ConfigureSemantic(ctx)
}
func (a *Application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	done, ok := a.requests.Start()
	if !ok {
		a.HTTP.ServeUnavailable(w, r)
		return
	}
	defer done()
	a.HTTP.ServeHTTP(w, r)
}
func (a *Application) drainProducers(ctx context.Context) error {
	if a.proactive != nil {
		a.proactive.Close()
	}
	// Stop plugin producers first. Accepted HTTP is then joined before sealing
	// owner callbacks that a committed settings request can still invoke.
	stages := []struct {
		name  string
		close func(context.Context) error
	}{}
	if a.Plugins != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"plugins", a.Plugins.Close})
	}
	if a.WASM != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"wasm", a.WASM.Close})
	}
	stages = append(stages, struct {
		name  string
		close func(context.Context) error
	}{"http", a.requests.Wait})
	if a.Engine != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"runtime", a.Engine.Runtime.CloseAndWait})
	}
	if a.proactive != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"proactive", a.proactive.CloseAndWait})
	}
	if a.experienceHTTPList != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"experience_http_list", a.experienceHTTPList.CloseAndWait})
	}
	if a.ExperienceBinding != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"experience", a.ExperienceBinding.CloseAndWait})
	}
	if a.SocialBinding != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"social_state", a.SocialBinding.CloseAndWait})
	}
	if a.Contextual != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"contextual", a.Contextual.CloseAndWait})
	}
	if a.MediaTasks != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"media_tasks", a.MediaTasks.CloseAndWait})
	}
	if a.Learning != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"learning", a.Learning.CloseAndWait})
	}
	if a.Semantic != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"semantic", a.Semantic.CloseAndWait})
	}
	if a.Maintenance != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"maintenance", a.Maintenance.CloseAndWait})
	}
	if a.models != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"models", a.models.CloseAndWait})
	}
	if a.EventStore != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"observability_events", a.EventStore.CloseAndWait})
	}
	if a.usageRetention != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"usage_retention", a.usageRetention.CloseAndWait})
	}
	if a.readPublisher != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"read_publication", a.readPublisher.CloseAndWait})
	}
	if a.Diagnostics != nil {
		stages = append(stages, struct {
			name  string
			close func(context.Context) error
		}{"diagnostics", a.Diagnostics.CloseAndWait})
	}
	for _, stage := range stages {
		emit(a.options.Logs, observability.Event{Level: "info", Module: "app", Code: "app.shutdown_wait", Stage: stage.name, Diagnostic: &observability.Diagnostic{Summary: "Waiting for application owner to drain", Operation: "app.shutdown", Status: "started"}})
		if err := stage.close(ctx); err != nil {
			emit(a.options.Logs, observability.Event{Level: "error", Module: "app", Code: "app.shutdown_incomplete", Stage: stage.name, Diagnostic: observability.Failed("Application shutdown did not drain", "app.shutdown", "app_shutdown_owner_not_drained", err)})
			return err
		}
	}
	return nil
}

func emit(logs observability.Emitter, event observability.Event) {
	if logs != nil {
		_ = logs.Emit(event)
	}
}

func (a *Application) emitEvent(event observability.Event) {
	if a != nil && a.EventStore != nil {
		a.EventStore.Enqueue(event)
	}
	if a != nil {
		emit(a.options.Logs, event)
	}
}

func (a *Application) observeModel(e modelservice.Event) {
	level := "info"
	switch e.Kind {
	case "failed":
		level = "error"
	case "retry":
		level = "warn"
	}
	fields := map[string]any{"modelId": e.ModelID, "candidateIndex": e.Index, "attempt": e.Attempt, "reason": e.Code}
	d := &observability.Diagnostic{Summary: "Model request: " + e.Kind, Operation: "model.request"}
	var failure *observability.Failure
	if e.MaxAttempts != 0 {
		fields["maxAttempts"] = e.MaxAttempts
		fields["timeoutMs"] = e.TimeoutMS
	}
	if e.FinalAttempt != 0 {
		fields["attempt"] = e.FinalAttempt
		fields["maxAttempts"] = e.FinalMaxAttempts
	}
	if e.Kind == "retry" {
		fields["delayMs"] = e.DelayMS
	}
	if e.ProviderID != "" {
		fields["providerId"] = e.ProviderID
	}
	if e.Role != "" {
		fields["role"] = e.Role
	}
	if e.APIModel != "" {
		fields["apiModel"] = e.APIModel
	}
	if e.Protocol != "" {
		fields["protocol"] = e.Protocol
	}
	if e.Kind == "failed" || (e.Kind == "retry" && e.DiagnosticCode != "") {
		code := e.Code
		if e.DiagnosticCode != "" {
			code = e.DiagnosticCode
		}
		fields["reason"] = code
		d.Summary = "Model provider request failed"
		d.Status = "failed"
		if e.Kind == "retry" {
			d.Status = "retrying"
			d.Summary = "Model provider request will retry"
		} else if code == "request_cancelled" {
			level = "warn"
			d.Status = "cancelled"
			d.Summary = "Model request cancelled by caller"
		}
		failure = &observability.Failure{Code: code, SystemCode: e.SystemCode, Retryable: e.Retryable}
		d.Failure = failure
		if e.HTTPStatus != nil {
			fields["httpStatus"] = *e.HTTPStatus
			failure.HTTPStatus = *e.HTTPStatus
		}
	}
	if failure != nil && e.StreamCauseCode != "" {
		fields["causeCode"] = e.StreamCauseCode
		fields["errorCode"] = e.StreamCauseCode
		where := e.StreamLocation
		detail := e.StreamCauseCode
		if e.Protocol != "" {
			detail = e.Protocol + ": " + detail
		}
		if where.Frame != 0 {
			detail += fmt.Sprintf("; SSE frame #%d", where.Frame)
		}
		if where.Event != "" {
			detail += "; event=" + where.Event
		}
		if where.OutputIndex != nil {
			detail += fmt.Sprintf("; output_index=%d", *where.OutputIndex)
		}
		if where.PartIndex != nil {
			detail += fmt.Sprintf("; part_index=%d", *where.PartIndex)
		}
		if where.Field != "" {
			detail += "; field=" + where.Field
		}
		failure.Code = e.StreamCauseCode
		failure.Detail = detail
		d.Operation = "read_sse"
		d.Summary = "Model response stream failed"
	}
	if failure != nil {
		info := e.Upstream
		var extra []string
		for _, kv := range []struct{ k, v string }{{"upstreamCode", info.Code}, {"upstreamType", info.Type}, {"upstreamParam", info.Param}, {"upstreamRequestId", info.RequestID}} {
			if kv.v != "" {
				fields[kv.k] = kv.v
				extra = append(extra, kv.k+"="+kv.v)
			}
		}
		if info.UpstreamMessage != "" {
			fields["upstreamMessage"] = info.UpstreamMessage
			extra = append(extra, "Upstream: "+info.UpstreamMessage)
		} else if info.Message != "" {
			extra = append(extra, info.Message)
		}
		if len(extra) > 0 {
			if failure.Detail != "" {
				extra = append([]string{failure.Detail}, extra...)
			}
			failure.Detail = strings.Join(extra, "; ")
		}
	}
	a.emitEvent(observability.Event{Level: level, Module: "model", Code: "model." + e.Kind, Diagnostic: d, Fields: fields, SceneID: e.SceneID, TurnID: e.TurnID, Stage: e.Stage, DurationMS: e.DurationMS})
}

func (a *Application) observeRuntime(e botruntime.Event) {
	if e.ReplyTrace != nil {
		a.recordTurnMessageRelations(*e.ReplyTrace)
	}
	if e.ReplyTrace != nil && a.replyTraces != nil {
		if err := a.replyTraces.Record(context.Background(), *e.ReplyTrace); err != nil {
			emit(a.options.Logs, observability.Event{Level: "error", Module: "runtime", Code: "reply_trace.write_failed", Diagnostic: observability.Failed("Could not retain reply trace", "reply_trace.write", "reply_trace_write_failed", err), SceneID: e.SceneID, TurnID: e.TurnID})
		}
	}
	modelReported := modelservice.ReportedFailure(e.Cause) || e.FailureCode == "provider_stream_invalid" || e.FailureCode == "provider_stream_interrupted"
	streamFailed := e.Status == "failed" && modelReported
	if streamFailed && e.Stage != "turn" {
		// The model event has the provider root cause and the same turn ID.
		return
	}
	level := e.Level
	if streamFailed || e.OutcomeSummary {
		level = "warn"
	}
	if level == "" {
		level = "info"
		if e.Status == "failed" {
			level = "error"
		}
	}
	module := e.Module
	if module == "" {
		module = "runtime"
	}
	code := e.Code
	if code == "" {
		code = "runtime." + e.Stage + "." + e.Status
	}
	fields := map[string]any{"counts": e.Counts, "toolName": e.ToolName, "failureCode": e.FailureCode}
	if e.Reason != "" {
		fields["reason"] = e.Reason
	}
	if e.ReceiptState != "" {
		fields["receiptState"] = e.ReceiptState
	}
	d := &observability.Diagnostic{Summary: code, Status: e.Status, Operation: "runtime." + e.Stage}
	if e.Reason != "" {
		d.Summary = e.Stage + ": " + e.Reason
	}
	if streamFailed || e.OutcomeSummary {
		delete(fields, "failureCode")
		d.Reference = true
		d.Summary = "Turn stopped; see the root error for this turn."
		d.Status = ""
		if streamFailed {
			fields["modelFailureCode"] = e.FailureCode
		}
	} else if e.Status == "failed" || e.Status == "partial" {
		cause := e.FailureCode
		if cause == "" || (cause == "runtime_operation_failed" && e.Reason != "") {
			cause = e.Reason
		}
		if cause == "" {
			cause = code
		}
		d.Failure = observability.Classify(cause, e.Cause)
	}
	a.emitEvent(observability.Event{Level: level, Module: module, Code: code, Diagnostic: d, SceneID: e.SceneID, TurnID: e.TurnID, Stage: e.Stage, Fields: fields})
}
