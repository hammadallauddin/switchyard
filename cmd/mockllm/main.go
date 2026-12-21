// Command mockllm runs the stand-in LLM provider: a fake Gemini and
// OpenAI-compatible API that the gateway calls instead of the real providers
// in tests, the local Compose stack and the demo. Faults are injected over
// /_mock (see internal/mockllm). It is test infrastructure, not a product
// service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/hammadallauddin/switchyard/internal/mockllm"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	serviceName = "mockllm"
	// envProfile picks the config file (configuration-<profile>.yml).
	envProfile = "PROFILE"
	// envLogLevel sets the log level (debug, info, warn, error); default info.
	envLogLevel = "LOG_LEVEL"
	// defaultProfile is used when PROFILE is unset.
	defaultProfile = "local"
	// configPathFormat locates a profile's config file from the working directory.
	configPathFormat = "resources/configs/mockllm/configuration-%s.yml"
	// defaultDrainTimeout is how long in-flight requests get on shutdown.
	defaultDrainTimeout = 10 * time.Second
	// readHeaderTimeout bounds slow clients; there is no write timeout, so
	// slow streams are not cut.
	readHeaderTimeout = 5 * time.Second
)

var (
	errMissingListen  = errors.New("listen is required")
	errNegativeDelay  = errors.New("chunk_delay must not be negative")
	errNegativeDrain  = errors.New("drain_timeout must not be negative")
	errUnexpectedArgs = errors.New("unexpected arguments")
)

// config is configuration-<profile>.yml.
type config struct {
	source       string        // the file loaded, logged at startup; not read from YAML
	Listen       string        `yaml:"listen"`        // address to serve on, e.g. ":8080"
	Reply        string        `yaml:"reply"`         // the answer to every request; empty uses the default
	ChunkDelay   time.Duration `yaml:"chunk_delay"`   // pause between streamed chunks
	DrainTimeout time.Duration `yaml:"drain_timeout"` // zero uses defaultDrainTimeout
}

func main() {
	logger := platform.NewLogger(serviceName, version(), os.Getenv(envLogLevel))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	if err := Run(ctx, logger, os.Args[1:], os.Getenv); err != nil {
		logger.Error("mockllm stopped", slog.Any("error", err))
		stop() // os.Exit skips deferred calls
		os.Exit(1)
	}
	stop()
}

// Run loads the config and serves the mock until ctx is done. args may hold
// -config <path>; without it the PROFILE env var picks the file.
func Run(ctx context.Context, logger *slog.Logger, args []string, getenv func(string) string) error {
	cfg, err := loadConfig(args, getenv)
	if err != nil {
		return err
	}
	health := platform.NewHealth(nil)
	mux := http.NewServeMux()
	mux.Handle("/", mockllm.NewServer(mockllm.Config{Reply: cfg.Reply, ChunkDelay: cfg.ChunkDelay}).Handler())
	mux.Handle("GET /healthz", health)
	mux.Handle("GET /readyz", health)
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           platform.AccessLog(logger, "/healthz", "/readyz")(mux),
		ReadHeaderTimeout: readHeaderTimeout,
	}
	logger.Info("mockllm listening", slog.String("addr", cfg.Listen), slog.String("config", cfg.source))
	go func() {
		<-ctx.Done()
		health.SetNotReady()
	}()
	if err := platform.ListenAndServe(ctx, server, cfg.DrainTimeout); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	logger.Info("mockllm stopped cleanly")
	return nil
}

// loadConfig reads the file named by -config, or the PROFILE's file.
func loadConfig(args []string, getenv func(string) string) (config, error) {
	profile := getenv(envProfile)
	if profile == "" {
		profile = defaultProfile
	}
	flags := flag.NewFlagSet(serviceName, flag.ContinueOnError)
	path := flags.String("config", fmt.Sprintf(configPathFormat, profile), "path to the YAML config")
	if err := flags.Parse(args); err != nil {
		return config{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return config{}, fmt.Errorf("%w: %v", errUnexpectedArgs, flags.Args())
	}
	cfg := config{source: *path}
	if err := platform.LoadYAML(*path, &cfg); err != nil {
		return config{}, err
	}
	if cfg.DrainTimeout == 0 {
		cfg.DrainTimeout = defaultDrainTimeout
	}
	return cfg, cfg.validate()
}

// validate reports every invalid setting.
func (c config) validate() error {
	var errs []error
	if c.Listen == "" {
		errs = append(errs, errMissingListen)
	}
	if c.ChunkDelay < 0 {
		errs = append(errs, errNegativeDelay)
	}
	if c.DrainTimeout < 0 {
		errs = append(errs, errNegativeDrain)
	}
	return errors.Join(errs...)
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
