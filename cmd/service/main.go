// Command service runs Switchyard, the LLM traffic control plane. It is
// the project's one binary: the gateway, control plane and ledger plug
// into it as they are built. Today it serves health checks, logs access
// and shuts down gracefully.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	// binaryName names the flag set and the error logged when no config
	// (and so no service name) could be loaded.
	binaryName = "switchyard"
	// envProfile picks the config file (configuration-<profile>.yaml).
	envProfile = "PROFILE"
	// defaultProfile is used when PROFILE is unset.
	defaultProfile = "local"
	// configPathFormat locates a profile's config file from the working directory.
	configPathFormat = "resources/config/configuration-%s.yaml"
	// defaultDrainTimeout is how long in-flight requests get on shutdown.
	defaultDrainTimeout = 10 * time.Second
	// maxPort is the highest TCP port.
	maxPort = 65535
	// defaultReadHeaderTimeout bounds slow clients when the config sets
	// none; there is no write timeout, so slow streams are not cut.
	defaultReadHeaderTimeout = 5 * time.Second
)

var (
	errInvalidPort    = errors.New("server.port must be between 1 and 65535")
	errNegativeDrain  = errors.New("server.drain_timeout must not be negative")
	errNegativeHeader = errors.New("server.read_header_timeout must not be negative")
	errMissingName    = errors.New("service.name is required")
	errInvalidLevel   = errors.New("log.level must be debug, info, warn or error")
	errUnexpectedArgs = errors.New("unexpected arguments")
)

// config is configuration-<profile>.yaml: every setting of the service,
// one block per concern.
type config struct {
	source  string        // the file loaded, logged at startup; not read from YAML
	Service serviceConfig `yaml:"service"`
	Log     logConfig     `yaml:"log"`
	Server  serverConfig  `yaml:"server"`
}

// serviceConfig identifies the service in logs (and later metrics and traces).
type serviceConfig struct {
	Name string `yaml:"name"`
}

// logConfig is the logging block.
type logConfig struct {
	Level string `yaml:"level"` // debug, info, warn or error; empty means info
}

// serverConfig is the HTTP server block.
type serverConfig struct {
	Port              int           `yaml:"port"`                // TCP port, on every interface
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"` // zero uses defaultReadHeaderTimeout
	DrainTimeout      time.Duration `yaml:"drain_timeout"`       // zero uses defaultDrainTimeout
}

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
	health := platform.NewHealth(nil)
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health)
	mux.Handle("GET /readyz", health)
	server := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Server.Port),
		Handler:           platform.AccessLog(logger, "/healthz", "/readyz")(mux),
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
	}
	logger.Info("listening", slog.Int("port", cfg.Server.Port), slog.String("config", cfg.source))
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

// loadConfig reads the file named by -config, or the PROFILE's file.
func loadConfig(args []string, getenv func(string) string) (config, error) {
	profile := getenv(envProfile)
	if profile == "" {
		profile = defaultProfile
	}
	flags := flag.NewFlagSet(binaryName, flag.ContinueOnError)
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
	if cfg.Server.DrainTimeout == 0 {
		cfg.Server.DrainTimeout = defaultDrainTimeout
	}
	if cfg.Server.ReadHeaderTimeout == 0 {
		cfg.Server.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
	return cfg, cfg.validate()
}

// validate reports every invalid setting.
func (c config) validate() error {
	var errs []error
	if c.Service.Name == "" {
		errs = append(errs, errMissingName)
	}
	if !validLevel(c.Log.Level) {
		errs = append(errs, errInvalidLevel)
	}
	if c.Server.Port < 1 || c.Server.Port > maxPort {
		errs = append(errs, errInvalidPort)
	}
	if c.Server.DrainTimeout < 0 {
		errs = append(errs, errNegativeDrain)
	}
	if c.Server.ReadHeaderTimeout < 0 {
		errs = append(errs, errNegativeHeader)
	}
	return errors.Join(errs...)
}

// validLevel reports whether level is a log level slog knows, or empty.
func validLevel(level string) bool {
	if level == "" {
		return true
	}
	var parsed slog.Level
	return parsed.UnmarshalText([]byte(level)) == nil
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
