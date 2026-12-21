// Command service runs Switchyard, the LLM traffic control plane. It is
// the project's one binary: the gateway, control plane and ledger plug
// into it as they are built. Today it serves the OpenAI-compatible gateway
// over the providers and routes in its config, plus health checks.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"syscall"

	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/infra/rest"
	"github.com/hammadallauddin/switchyard/internal/platform"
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

// Run loads the config and serves until ctx is done, logging to logOutput.
// args may hold -config <path>; without it the PROFILE env var picks the
// file. The logger is built from the config, so a config error is
// returned, not logged.
func Run(ctx context.Context, logOutput io.Writer, args []string, getenv func(string) string) error {
	cfg, err := loadConfig(args, getenv)
	if err != nil {
		return err
	}
	logger := platform.NewLogger(logOutput, cfg.Service.Name, version(), cfg.Log.Level)
	providers, err := cfg.buildProviders(getenv)
	if err != nil {
		return err
	}
	route := cfg.route()
	health := platform.NewHealth(nil)
	controllers := rest.Controllers{
		Health: rest.NewHealthController(health),
		Chat:   rest.NewChatController(routing.New(providers, cfg.routerOptions()), route, logger),
		Docs:   rest.NewDocsController(),
	}
	server := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Server.Port),
		Handler:           rest.NewHandler(logger, controllers),
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
	}
	logger.Info("listening", slog.Int("port", cfg.Server.Port), slog.String("config", cfg.source),
		slog.Int("providers", len(providers)), slog.Any("model_chain", modelNames(route)))
	go func() {
		<-ctx.Done()
		health.SetNotReady()
	}()
	if err := platform.ListenAndServe(ctx, server, cfg.Server.DrainTimeout); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	logger.Info("stopped cleanly")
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
