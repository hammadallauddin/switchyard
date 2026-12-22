// Command service runs Switchyard, the LLM traffic control plane. It is
// the project's one binary: the gateway, control plane and ledger plug
// into it as they are built. Today it serves the OpenAI-compatible gateway
// over the providers and model chain in its config, health checks, and,
// when controlplane.enabled is set, the admin API for teams and API keys,
// backed by PostgreSQL, with domain events relayed to Kafka.
//
// This file is the composition root: it opens every resource the service
// uses, injects them into the services, builds the HTTP server, and owns
// startup and graceful shutdown. Business logic never goes here.
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/app/admin"
	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/infra/outboxrelay"
	"github.com/hammadallauddin/switchyard/internal/infra/postgres"
	"github.com/hammadallauddin/switchyard/internal/infra/rest"
	"github.com/hammadallauddin/switchyard/internal/integrations/anthropic"
	"github.com/hammadallauddin/switchyard/internal/integrations/gemini"
	"github.com/hammadallauddin/switchyard/internal/integrations/openaicompat"
	"github.com/hammadallauddin/switchyard/internal/platform"
	"github.com/hammadallauddin/switchyard/resources/database"
)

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
//  1. Config and logger. A config error is returned, not logged, because
//     the logger is built from the config.
//  2. Resources: every outside system the service talks to (openResources).
//  3. Services, each given the resources it needs (newServices).
//  4. The HTTP server: port and timeouts (newServer).
//  5. Background work (the outbox relay) starts beside the server.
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
	logger := platform.NewLogger(logOutput, cfg.Service.Name, version(), cfg.Log.Level)

	res, err := openResources(ctx, cfg, logger, getenv)
	if err != nil {
		return err
	}
	defer res.close()

	svc, err := newServices(cfg, res, logger, getenv)
	if err != nil {
		return err
	}
	health := platform.NewHealth(res.ready)
	server := newServer(cfg.Server, rest.NewHandler(logger, svc.controllers(health, logger)))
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

// openControlPlane opens the database (migrating it when configured) and
// the Kafka producer, and makes sure the event topic exists.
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
	if r.kafka, err = platform.NewKafkaProducer(ctx, cfg.Kafka.Brokers, cfg.Service.Name); err != nil {
		return err
	}
	return platform.EnsureKafkaTopic(ctx, r.kafka, platform.KafkaTopic{
		Name: postgres.TenancyTopic, Partitions: cfg.Kafka.TopicPartitions, Replicas: cfg.Kafka.TopicReplicas,
	})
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
	// admin, adminAuth and relay are the control plane; nil while it is off.
	admin     *admin.Service
	adminAuth *rest.AdminAuth
	relay     *outboxrelay.Relay
}

// newServices builds the services, injecting the resources each one needs.
func newServices(cfg config, res *resources, logger *slog.Logger, getenv func(string) string) (services, error) {
	svc := services{
		router: routing.New(res.providers, cfg.routerOptions()),
		route:  cfg.route(),
	}
	if !cfg.ControlPlane.Enabled {
		return svc, nil
	}
	token, err := platform.LoadSecret(getenv, cfg.ControlPlane.AdminTokenVar)
	if err != nil {
		return services{}, fmt.Errorf("controlplane: %w", err)
	}
	repository := postgres.NewRepository(res.pool)
	if svc.adminAuth, err = rest.NewAdminAuth(
		token, cfg.ControlPlane.AdminMaxFailures, repository, time.Now, logger,
	); err != nil {
		return services{}, fmt.Errorf("controlplane: %w", err)
	}
	svc.admin = admin.NewService(repository, repository, time.Now, newID, rand.Reader)
	svc.relay = outboxrelay.New(postgres.NewOutbox(res.pool, time.Now), res.kafka, outboxrelay.Options{
		Interval: cfg.ControlPlane.OutboxInterval, BatchSize: cfg.ControlPlane.OutboxBatchSize,
	}, logger)
	return svc, nil
}

// controllers builds the HTTP controllers over the services.
func (s services) controllers(health *platform.Health, logger *slog.Logger) rest.Controllers {
	controllers := rest.Controllers{
		Health: rest.NewHealthController(health),
		Chat:   rest.NewChatController(s.router, s.route, logger),
		Docs:   rest.NewDocsController(),
	}
	if s.admin != nil {
		controllers.Admin = rest.NewAdminController(s.admin, s.adminAuth, time.Now, logger)
	}
	return controllers
}

// startBackground starts the work that runs beside the server (the outbox
// relay) and returns a function that stops it and waits for it to finish.
// The relay gets its own context, so it keeps relaying while requests
// drain after ctx ends.
func (s services) startBackground(ctx context.Context) (stop func()) {
	if s.relay == nil {
		return func() {}
	}
	relayCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var wg sync.WaitGroup
	wg.Go(func() { s.relay.Run(relayCtx) })
	return func() {
		cancel()
		wg.Wait()
	}
}

// newID returns a UUIDv7: unique, and ordered by creation time, so new rows
// land at the end of their primary-key index.
func newID() string {
	return uuid.Must(uuid.NewV7()).String()
}

// newServer builds the HTTP server from the server block. It sets no write
// timeout, so long streamed answers are not cut off; idle keep-alive
// connections are closed after cfg.IdleTimeout.
func newServer(cfg serverConfig, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Port),
		Handler:           handler,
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
