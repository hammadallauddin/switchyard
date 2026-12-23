// Command service runs Switchyard, the LLM traffic control plane. It is
// the project's one binary. It serves the OpenAI-compatible gateway over
// the providers and model chain in its config, and health checks. When
// controlplane.enabled is set it also runs the control plane (the admin
// API for teams and API keys, backed by PostgreSQL, with domain events
// relayed to Kafka; the gateway then accepts only active team keys, within
// their rate limits and budgets) and the ledger, which records every call's
// usage event from Kafka.
//
// This file is the composition root: it opens every resource the service
// uses, injects them into the services, builds the HTTP server, and owns
// startup and graceful shutdown. Business logic never goes here.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/app/access"
	"github.com/hammadallauddin/switchyard/internal/app/admin"
	"github.com/hammadallauddin/switchyard/internal/app/completion"
	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/retention"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/infra/changefeed"
	"github.com/hammadallauddin/switchyard/internal/infra/metrics"
	"github.com/hammadallauddin/switchyard/internal/infra/outboxrelay"
	"github.com/hammadallauddin/switchyard/internal/infra/postgres"
	"github.com/hammadallauddin/switchyard/internal/infra/rest"
	"github.com/hammadallauddin/switchyard/internal/infra/usagefeed"
	"github.com/hammadallauddin/switchyard/internal/infra/valkey"
	"github.com/hammadallauddin/switchyard/internal/integrations/anthropic"
	"github.com/hammadallauddin/switchyard/internal/integrations/gemini"
	"github.com/hammadallauddin/switchyard/internal/integrations/openaicompat"
	"github.com/hammadallauddin/switchyard/internal/platform"
	"github.com/hammadallauddin/switchyard/resources/database"
)

// usageFlushTimeout bounds how long shutdown waits for usage events to send.
const usageFlushTimeout = 5 * time.Second

// telemetryFlushTimeout bounds how long shutdown waits for buffered traces
// and logs to send.
const telemetryFlushTimeout = 5 * time.Second

// tracerName is the instrumentation scope of the service's spans.
const tracerName = "github.com/hammadallauddin/switchyard"

// errKeysNotLoaded fails readiness until the gateway has its first key snapshot.
var errKeysNotLoaded = errors.New("team keys not loaded yet")

const (
	// binaryName names the flag set and the error logged when no config
	// (and so no service name) could be loaded.
	binaryName = "switchyard"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	if err := Run(ctx, os.Stdout, os.Args[1:], os.Getenv); err != nil {
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error(binaryName+" stopped", slog.Any("error", err))
		stop() // os.Exit skips deferred calls
		os.Exit(1)
	}
	stop()
}

// Run starts the service and serves until ctx is done, logging to
// logOutput. args may hold -config <path>; without it the PROFILE env var
// picks the file. getenv supplies secrets. The steps, in order:
//
//  1. Config, telemetry (traces and logs over OTLP, a metrics registry)
//     and the logger. A config error is returned, not logged, because the
//     logger is built from the config.
//  2. Resources: every outside system the service talks to (openResources).
//  3. Services, each given the resources it needs (newServices).
//  4. The HTTP server: port and timeouts (newServer); pprof on the debug
//     port, when set.
//  5. Background work (the outbox relay, the key sync) starts beside the
//     server.
//  6. Serve, then shut down gracefully (serve); stop the background work
//     once requests have drained, so their events are still relayed; close
//     the resources.
//
// There is no worker pool: net/http runs each request on its own goroutine.
func Run(ctx context.Context, logOutput io.Writer, args []string, getenv func(string) string) error {
	cfg, err := loadConfig(args, getenv)
	if err != nil {
		return err
	}
	telemetry, err := platform.SetupTelemetry(ctx, cfg.Service.Name, version(), cfg.Telemetry.endpoints())
	if err != nil {
		return err
	}
	logger := newLogger(logOutput, cfg, telemetry)
	defer flushTelemetry(ctx, telemetry, logger)
	registry := platform.NewMetricsRegistry()

	res, err := openResources(ctx, cfg, logger, getenv)
	if err != nil {
		return err
	}
	defer res.close()

	svc, err := newServices(cfg, res, logger, getenv, observers{
		gateway: metrics.NewGateway(registry), controlPlane: metrics.NewControlPlane(registry),
		tracing: rest.Tracing{Tracer: telemetry.Tracer.Tracer(tracerName), Propagator: telemetry.Propagator},
	})
	if err != nil {
		return err
	}
	metrics.RegisterGatewayState(registry, svc.gatewayState())
	health := platform.NewHealth(svc.ready(res))
	controllers := svc.controllers(health, logger)
	controllers.Metrics = rest.NewMetricsController(platform.MetricsHandler(registry))
	server := newServer(cfg.Server, rest.NewHandler(logger, controllers))
	debugDone, err := serveDebug(ctx, cfg.Server)
	if err != nil {
		return err
	}
	defer func() { <-debugDone }()
	stopBackground := svc.startBackground(ctx)

	logger.Info("listening", slog.Int("port", cfg.Server.Port), slog.String("config", cfg.source),
		slog.Int("providers", len(res.providers)), slog.Any("model_chain", modelNames(svc.route)),
		slog.Bool("controlplane", cfg.ControlPlane.Enabled))
	err = serve(ctx, server, health, cfg.Server)
	stopBackground()
	if err != nil {
		return err
	}
	logger.Info("stopped cleanly")
	return nil
}

// resources holds the outside systems the service talks to. Each is opened
// once, in openResources, and closed in close, in reverse order.
type resources struct {
	// providers are the LLM gateway's upstreams, by config name.
	providers map[string]provider.Provider
	// httpClient is shared by every provider, so connections are pooled.
	// Timeouts are set per call, not here.
	httpClient *http.Client
	// pool is the PostgreSQL connection pool (control plane only; else nil).
	pool *pgxpool.Pool
	// kafka produces domain events (control plane only; else nil).
	kafka *kgo.Client
	// tenancyFeed reads the control plane's events back, so the gateway
	// reloads its keys when they change (control plane only; else nil).
	tenancyFeed *kgo.Client
	// valkey holds the rate limit buckets (control plane only; else nil).
	valkey *redis.Client
	// ledgerFeed reads usage events into the ledger, as a member of the
	// ledger's consumer group (control plane only; else nil).
	ledgerFeed *kgo.Client
}

// openResources opens every resource the config names; if one fails, the
// ones already open are closed.
func openResources(
	ctx context.Context, cfg config, logger *slog.Logger, getenv func(string) string,
) (*resources, error) {
	res := &resources{httpClient: &http.Client{}}
	providers, err := openProviders(cfg.Providers, res.httpClient, getenv)
	if err != nil {
		return nil, err
	}
	res.providers = providers
	if cfg.ControlPlane.Enabled {
		if err := res.openControlPlane(ctx, cfg, logger, getenv); err != nil {
			res.close()
			return nil, err
		}
	}
	return res, nil
}

// openControlPlane opens the database (migrating it when configured),
// Kafka (openKafka) and Valkey.
func (r *resources) openControlPlane(
	ctx context.Context, cfg config, logger *slog.Logger, getenv func(string) string,
) error {
	dsn, err := platform.LoadSecret(getenv, cfg.Database.DSNVar)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if r.pool, err = platform.OpenPostgres(ctx, dsn, platform.PostgresPool{
		MaxConns: cfg.Database.MaxConns, MinConns: cfg.Database.MinConns,
	}); err != nil {
		return err
	}
	if cfg.Database.Migrate {
		applied, err := platform.MigratePostgres(ctx, r.pool, database.Migrations())
		if err != nil {
			return err
		}
		logger.Info("database migrated", slog.Int("applied", applied))
	}
	if err := r.openKafka(ctx, cfg); err != nil {
		return err
	}
	password, err := platform.LoadSecret(getenv, cfg.Valkey.PasswordVar)
	if err != nil {
		return fmt.Errorf("valkey: %w", err)
	}
	r.valkey, err = platform.OpenValkey(ctx, platform.ValkeyServer{
		Addr: cfg.Valkey.Addr, Username: cfg.Valkey.Username, Password: password,
	})
	return err
}

// openKafka connects the event producer, makes sure the topics exist, and
// connects the consumers: the gateway's tenancy change feed and the
// ledger's usage consumer.
func (r *resources) openKafka(ctx context.Context, cfg config) error {
	var err error
	if r.kafka, err = platform.NewKafkaProducer(ctx, cfg.Kafka.Brokers, cfg.Service.Name); err != nil {
		return err
	}
	for _, topic := range []string{postgres.TenancyTopic, usagefeed.Topic} {
		if err := platform.EnsureKafkaTopic(ctx, r.kafka, platform.KafkaTopic{
			Name: topic, Partitions: cfg.Kafka.TopicPartitions, Replicas: cfg.Kafka.TopicReplicas,
		}); err != nil {
			return err
		}
	}
	if r.tenancyFeed, err = platform.NewKafkaConsumer(
		ctx, cfg.Kafka.Brokers, cfg.Service.Name, postgres.TenancyTopic,
	); err != nil {
		return err
	}
	if r.ledgerFeed, err = platform.NewKafkaGroupConsumer(ctx, cfg.Kafka.Brokers, cfg.Service.Name, platform.KafkaGroup{
		Name: usagefeed.Group, Topic: usagefeed.Topic,
	}); err != nil {
		return err
	}
	return nil
}

// ready reports whether the service can do its work: with the control
// plane on, the database must answer.
func (r *resources) ready(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	if err := r.pool.Ping(ctx); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	return nil
}

// close releases the resources, in reverse order of opening.
func (r *resources) close() {
	if r.ledgerFeed != nil {
		r.ledgerFeed.Close()
	}
	if r.valkey != nil {
		_ = r.valkey.Close()
	}
	if r.tenancyFeed != nil {
		r.tenancyFeed.Close()
	}
	if r.kafka != nil {
		r.kafka.Close()
	}
	if r.pool != nil {
		r.pool.Close()
	}
	r.httpClient.CloseIdleConnections()
}

// openProviders builds every provider instance, reading each key from the
// environment variable its config names.
func openProviders(
	instances []providerConfig, client *http.Client, getenv func(string) string,
) (map[string]provider.Provider, error) {
	factory := provider.NewFactory()
	gemini.Register(factory)
	openaicompat.Register(factory)
	anthropic.Register(factory)
	providers := make(map[string]provider.Provider, len(instances))
	for _, instance := range instances {
		var key platform.Secret
		if instance.KeyVar != "" {
			var err error
			if key, err = platform.LoadSecret(getenv, instance.KeyVar); err != nil {
				return nil, fmt.Errorf("provider %s: %w", instance.Name, err)
			}
		}
		built, err := factory.Build(provider.Config{
			Name: instance.Name, Type: instance.Type, BaseURL: instance.BaseURL, APIKey: key, Timeout: instance.Timeout,
		}, client)
		if err != nil {
			return nil, err
		}
		providers[instance.Name] = built
	}
	return providers, nil
}

// services holds the use cases, each built from the resources it needs.
type services struct {
	// router sends each chat request along the model chain: retries,
	// backoff, fallback and circuit breakers.
	router *routing.Router
	// route is the model chain every AI request takes.
	route policy.Route
	// The control plane; all nil while it is off.
	admin     *admin.Service
	adminAuth *rest.AdminAuth
	relay     *outboxrelay.Relay
	// keys is the gateway's snapshot of active team keys, kept current by
	// keySync from the database and the tenancy events in tenancyFeed.
	keys        *access.Store
	keySync     *access.Syncer
	tenancyFeed *kgo.Client
	// limiter holds each team to its rate limit.
	limiter *valkey.Limiter
	// completions answers chat requests; with the control plane on, within
	// each team's budget, publishing a usage event per call.
	completions *completion.Service
	usage       *usagefeed.Publisher
	// ledger holds every call's usage and the spend totals reports read.
	ledger *postgres.Ledger
	// usageConsumer records each usage event in the ledger; retention
	// deletes the ledger's old raw events.
	usageConsumer *usagefeed.Consumer
	retention     *retention.Job
	// budget is each team's monthly spend, shared through Valkey.
	budget *spending.Tracker
	// gatewayMetrics observes requests, calls and refusals for Prometheus.
	gatewayMetrics *metrics.Gateway
	// tracing traces requests, provider attempts and the ledger's work.
	tracing rest.Tracing
	logger  *slog.Logger
}

// observers are the metrics and traces the services report to.
type observers struct {
	gateway      *metrics.Gateway
	controlPlane *metrics.ControlPlane
	tracing      rest.Tracing
}

// newServices builds the services, injecting the resources each one needs.
func newServices(
	cfg config, res *resources, logger *slog.Logger, getenv func(string) string, observed observers,
) (services, error) {
	routerOptions := cfg.routerOptions()
	routerOptions.Tracer = observed.tracing.Tracer
	svc := services{
		router:         routing.New(res.providers, routerOptions),
		route:          cfg.route(),
		gatewayMetrics: observed.gateway,
		tracing:        observed.tracing,
		logger:         logger,
	}
	if !cfg.ControlPlane.Enabled {
		svc.completions = completion.New(svc.router, svc.route, completion.Deps{Now: time.Now, NewID: newID})
		return svc, nil
	}
	token, err := platform.LoadSecret(getenv, cfg.ControlPlane.AdminTokenVar)
	if err != nil {
		return services{}, fmt.Errorf("controlplane: %w", err)
	}
	repository := postgres.NewRepository(res.pool)
	if svc.adminAuth, err = rest.NewAdminAuth(
		token, cfg.ControlPlane.AdminMaxFailures, observed.controlPlane.Auditor(repository), time.Now, logger,
	); err != nil {
		return services{}, fmt.Errorf("controlplane: %w", err)
	}
	svc.admin = admin.NewService(repository, repository, time.Now, newID, rand.Reader)
	outbox := postgres.NewOutbox(res.pool, time.Now)
	svc.relay = outboxrelay.New(outbox, observed.controlPlane.Producer(res.kafka), outboxrelay.Options{
		Interval: cfg.ControlPlane.OutboxInterval, BatchSize: cfg.ControlPlane.OutboxBatchSize,
	}, logger)
	svc.keys = &access.Store{}
	svc.keySync = access.NewSyncer(repository, svc.keys, access.SyncerOptions{
		Poll: cfg.ControlPlane.KeysPollInterval,
	}, logger)
	svc.tenancyFeed = res.tenancyFeed
	svc.limiter = valkey.NewLimiter(res.valkey, time.Now)
	svc.ledger = postgres.NewLedger(res.pool, time.Now)
	// A month's counter missing from Valkey (expired, or lost with Valkey's
	// data) starts from what the ledger has recorded.
	svc.budget = spending.NewTracker(valkey.NewSpendCounter(res.valkey), svc.ledger, spending.Options{
		Replicas: cfg.ControlPlane.GatewayReplicas, Now: time.Now,
	}, logger)
	svc.usage = usagefeed.New(res.kafka, observed.tracing.Propagator, logger)
	svc.usageConsumer = usagefeed.NewConsumer(res.ledgerFeed, observed.controlPlane.LedgerStore(svc.ledger),
		usagefeed.ConsumerOptions{
			Observer: observed.controlPlane, Tracer: observed.tracing.Tracer, Propagator: observed.tracing.Propagator,
		}, logger)
	svc.retention = retention.New(observed.controlPlane.Pruner(svc.ledger), retention.Options{
		Keep: cfg.Ledger.Retention.Keep, Every: cfg.Ledger.Retention.Every, BatchSize: cfg.Ledger.Retention.BatchSize,
	}, logger)
	svc.completions = completion.New(svc.router, svc.route, completion.Deps{
		Budget: svc.budget, Usage: svc.usage, Observer: observed.gateway, Now: time.Now, NewID: newID,
	})
	return svc, nil
}

// gatewayState is what the gateway metrics read at scrape time; with the
// control plane off, only the breakers.
func (s services) gatewayState() metrics.GatewayState {
	state := metrics.GatewayState{Breakers: s.router.BreakerStates, Now: time.Now}
	if s.budget != nil {
		state.BudgetDegraded = s.budget.Degraded
		state.SnapshotLoadedAt = s.keys.LoadedAt
		state.ActiveKeys = func() int {
			if snapshot := s.keys.Current(); snapshot != nil {
				return snapshot.Len()
			}
			return 0
		}
		state.UsageDropped = s.usage.Dropped
	}
	return state
}

// ready is the readiness check: the resources answer and, with the control
// plane on, the gateway has loaded its keys.
func (s services) ready(res *resources) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := res.ready(ctx); err != nil {
			return err
		}
		if s.keys != nil && !s.keys.Ready() {
			return errKeysNotLoaded
		}
		return nil
	}
}

// controllers builds the HTTP controllers over the services.
func (s services) controllers(health *platform.Health, logger *slog.Logger) rest.Controllers {
	controllers := rest.Controllers{
		Requests: s.gatewayMetrics,
		Tracing:  s.tracing,
		Health:   rest.NewHealthController(health),
		Chat:     rest.NewChatController(s.completions, s.gatewayMetrics, logger),
		Docs:     rest.NewDocsController(),
	}
	if s.admin != nil {
		controllers.Admin = rest.NewAdminController(s.admin, s.adminAuth, time.Now, logger)
		controllers.Ledger = rest.NewLedgerController(s.ledger, s.admin, time.Now, logger)
		controllers.Keys = rest.NewKeyAuth(s.keys, time.Now)
		controllers.Limits = rest.NewRateLimit(s.limiter, s.gatewayMetrics, logger)
	}
	return controllers
}

// startBackground starts the work that runs beside the server (the outbox
// relay, the key sync and its change feed, the ledger's usage consumer and
// its retention job) and returns a function that
// stops it and waits for it to finish. The work gets its own context, so
// events are still relayed and keys still synced while requests drain
// after ctx ends.
func (s services) startBackground(ctx context.Context) (stop func()) {
	if s.relay == nil {
		return func() {}
	}
	backgroundCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	changes := make(chan struct{}, 1)
	var workers sync.WaitGroup
	workers.Go(func() { s.relay.Run(backgroundCtx) })
	workers.Go(func() { changefeed.Watch(backgroundCtx, s.tenancyFeed, changes, s.logger) })
	workers.Go(func() { s.keySync.Run(backgroundCtx, changes) })
	workers.Go(func() { s.usageConsumer.Run(backgroundCtx) })
	workers.Go(func() { s.retention.Run(backgroundCtx) })
	return func() {
		// The last requests have finished: send their usage events first.
		flushCtx, flushCancel := context.WithTimeout(backgroundCtx, usageFlushTimeout)
		if err := s.usage.Flush(flushCtx); err != nil {
			s.logger.Warn("usage events not all sent before shutdown", slog.Any("error", err))
		}
		flushCancel()
		cancel()
		workers.Wait()
	}
}

// newID returns a UUIDv7: unique, and ordered by creation time, so new rows
// land at the end of their primary-key index.
func newID() string {
	return uuid.Must(uuid.NewV7()).String()
}

// newLogger is the service's logger: JSON to logOutput and, when logs are
// exported, to the telemetry log handler too.
func newLogger(logOutput io.Writer, cfg config, telemetry *platform.Telemetry) *slog.Logger {
	var extra []slog.Handler
	if telemetry.LogHandler != nil {
		extra = append(extra, telemetry.LogHandler)
	}
	return platform.NewLogger(logOutput, cfg.Service.Name, version(), cfg.Log.Level, extra...)
}

// flushTelemetry sends the traces and logs still buffered, within
// telemetryFlushTimeout, even after ctx has ended.
func flushTelemetry(ctx context.Context, telemetry *platform.Telemetry, logger *slog.Logger) {
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telemetryFlushTimeout)
	defer cancel()
	if err := telemetry.Shutdown(flushCtx); err != nil {
		logger.Warn("telemetry not all sent before shutdown", slog.Any("error", err))
	}
}

// serveDebug serves pprof on cfg.DebugPort until ctx ends; the returned
// channel closes when it has stopped. With no debug port it is closed at
// once. Listening happens before it returns, so a port in use fails
// startup.
func serveDebug(ctx context.Context, cfg serverConfig) (<-chan struct{}, error) {
	done := make(chan struct{})
	if cfg.DebugPort == 0 {
		close(done)
		return done, nil
	}
	server := &http.Server{
		Addr: ":" + strconv.Itoa(cfg.DebugPort), Handler: platform.DebugHandler(), ReadHeaderTimeout: cfg.ReadHeaderTimeout,
	}
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", server.Addr)
	if err != nil {
		return nil, fmt.Errorf("debug port: %w", err)
	}
	go func() {
		defer close(done)
		_ = platform.Serve(ctx, server, listener, cfg.DrainTimeout)
	}()
	return done, nil
}

// newServer builds the HTTP server from the server block. It sets no write
// timeout, so long streamed answers are not cut off; idle keep-alive
// connections are closed after cfg.IdleTimeout.
func newServer(cfg serverConfig, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Port),
		Handler:           platform.RealIP(cfg.trustedProxies(), handler),
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}
}

// serve runs server until ctx is done, then shuts down gracefully:
//
//  1. /ready turns 503, and the server keeps serving for cfg.ShutdownDelay,
//     so load balancers see it and stop sending new traffic first.
//  2. New connections are refused, and in-flight requests get
//     cfg.DrainTimeout to finish; after that they are cancelled.
//
// ShutdownDelay plus DrainTimeout must fit in the platform's grace period
// (30s on Kubernetes by default), with a margin.
func serve(ctx context.Context, server *http.Server, health *platform.Health, cfg serverConfig) error {
	serving, stopServing := context.WithCancel(context.WithoutCancel(ctx))
	defer stopServing()
	go func() {
		select {
		case <-ctx.Done():
		case <-serving.Done():
			return // the server stopped by itself
		}
		health.SetNotReady()
		delay := time.NewTimer(cfg.ShutdownDelay)
		defer delay.Stop()
		<-delay.C
		stopServing()
	}()
	if err := platform.ListenAndServe(serving, server, cfg.DrainTimeout); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// modelNames lists the chain as provider/model, for the startup log.
func modelNames(route policy.Route) []string {
	names := make([]string, len(route.Entries))
	for i, entry := range route.Entries {
		names[i] = entry.Provider + "/" + entry.Model
	}
	return names
}

// version is the VCS revision the binary was built from, or "dev".
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return "dev"
}
