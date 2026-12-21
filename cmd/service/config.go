package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/integrations/anthropic"
	"github.com/hammadallauddin/switchyard/internal/integrations/gemini"
	"github.com/hammadallauddin/switchyard/internal/integrations/openaicompat"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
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
	// defaultMaxOutputTokens caps an answer when a route entry sets no limit.
	defaultMaxOutputTokens = 2048
)

var (
	errInvalidPort     = errors.New("server.port must be between 1 and 65535")
	errNegativeDrain   = errors.New("server.drain_timeout must not be negative")
	errNegativeHeader  = errors.New("server.read_header_timeout must not be negative")
	errMissingName     = errors.New("service.name is required")
	errInvalidLevel    = errors.New("log.level must be debug, info, warn or error")
	errUnexpectedArgs  = errors.New("unexpected arguments")
	errNoProviderName  = errors.New("name is required")
	errDuplicateName   = errors.New("is defined twice")
	errUnknownProvider = errors.New("is not in providers")
	errNegativeSetting = errors.New("must not be negative")
)

// config is configuration-<profile>.yaml: every setting of the service,
// one block per concern.
type config struct {
	source    string           // the file loaded, logged at startup; not read from YAML
	Service   serviceConfig    `yaml:"service"`
	Log       logConfig        `yaml:"log"`
	Server    serverConfig     `yaml:"server"`
	Providers []providerConfig `yaml:"providers"`
	Routing   routingConfig    `yaml:"routing"`
	Model     modelConfig      `yaml:"model"`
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

// providerConfig is one provider instance. The key is read from the
// environment variable api_key_env names, never from this file.
type providerConfig struct {
	Name    string        `yaml:"name"`        // what routes refer to, e.g. gemini-primary
	Type    string        `yaml:"type"`        // gemini, openai, openai_compatible or anthropic
	BaseURL string        `yaml:"base_url"`    // empty uses the provider's public endpoint
	KeyVar  string        `yaml:"api_key_env"` // the env var holding the key (its name, never the key); empty when none
	Timeout time.Duration `yaml:"timeout"`     // per call; streams: until the answer starts
}

// routingConfig tunes retries, backoff and breakers; zero values use the
// router's defaults.
type routingConfig struct {
	Retries           *int          `yaml:"retries"` // nil uses the default; 0 disables retries
	BackoffBase       time.Duration `yaml:"backoff_base"`
	BackoffMax        time.Duration `yaml:"backoff_max"`
	BreakerFailures   int           `yaml:"breaker_failures"`
	BreakerCooldown   time.Duration `yaml:"breaker_cooldown"`
	RequestTimeout    time.Duration `yaml:"request_timeout"`
	StreamIdleTimeout time.Duration `yaml:"stream_idle_timeout"`
}

// modelConfig is the one model chain every AI request uses: the provider
// and model pairs tried in order.
type modelConfig struct {
	AttemptTimeout time.Duration `yaml:"attempt_timeout"`
	Chain          []entryConfig `yaml:"chain"`
}

type entryConfig struct {
	Provider        string `yaml:"provider"`
	Model           string `yaml:"model"`
	MaxOutputTokens int    `yaml:"max_output_tokens"` // zero uses defaultMaxOutputTokens
	Reasoning       string `yaml:"reasoning"`         // minimal, low, medium or high; empty: provider default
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
	for i := range cfg.Model.Chain {
		if cfg.Model.Chain[i].MaxOutputTokens == 0 {
			cfg.Model.Chain[i].MaxOutputTokens = defaultMaxOutputTokens
		}
	}
	if err := cfg.validate(); err != nil {
		return config{}, fmt.Errorf("invalid config %s: %w", *path, err)
	}
	return cfg, nil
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
	if c.Routing.Retries != nil && *c.Routing.Retries < 0 {
		errs = append(errs, fmt.Errorf("routing.retries %w", errNegativeSetting))
	}
	return errors.Join(append(errs, c.validateProvidersAndModel()...)...)
}

// validateProvidersAndModel checks provider names are unique and every
// chain entry names a configured provider.
func (c config) validateProvidersAndModel() []error {
	var errs []error
	providers := make(map[string]bool, len(c.Providers))
	for i, instance := range c.Providers {
		switch {
		case instance.Name == "":
			errs = append(errs, fmt.Errorf("providers[%d]: %w", i, errNoProviderName))
		case providers[instance.Name]:
			errs = append(errs, fmt.Errorf("providers[%d]: %s %w", i, instance.Name, errDuplicateName))
		}
		providers[instance.Name] = true
	}
	route := c.route()
	if err := route.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("model: %w", err))
	}
	for i, entry := range route.Entries {
		if entry.Provider != "" && !providers[entry.Provider] {
			errs = append(errs, fmt.Errorf("model.chain[%d]: provider %s %w", i, entry.Provider, errUnknownProvider))
		}
	}
	return errs
}

// buildProviders builds every provider instance, reading each key from
// the environment.
func (c config) buildProviders(getenv func(string) string) (map[string]provider.Provider, error) {
	factory := provider.NewFactory()
	gemini.Register(factory)
	openaicompat.Register(factory)
	anthropic.Register(factory)
	client := &http.Client{} // shared, so connections are pooled; timeouts are per call
	providers := make(map[string]provider.Provider, len(c.Providers))
	for _, instance := range c.Providers {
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

// route returns the model chain as the route every request takes.
func (c config) route() policy.Route {
	route := policy.Route{Alias: "model", AttemptTimeout: c.Model.AttemptTimeout}
	for _, entry := range c.Model.Chain {
		route.Entries = append(route.Entries, policy.Entry{
			Provider: entry.Provider, Model: entry.Model, MaxOutputTokens: entry.MaxOutputTokens,
			Reasoning: chat.Reasoning(entry.Reasoning),
		})
	}
	return route
}

// routerOptions returns the router defaults overridden by the routing block.
func (c config) routerOptions() routing.Options {
	opts := routing.DefaultOptions()
	set := func(dst *time.Duration, value time.Duration) {
		if value > 0 {
			*dst = value
		}
	}
	if c.Routing.Retries != nil {
		opts.Retries = *c.Routing.Retries
	}
	if c.Routing.BreakerFailures > 0 {
		opts.BreakerFailures = c.Routing.BreakerFailures
	}
	set(&opts.BackoffBase, c.Routing.BackoffBase)
	set(&opts.BackoffMax, c.Routing.BackoffMax)
	set(&opts.BreakerCooldown, c.Routing.BreakerCooldown)
	set(&opts.RequestTimeout, c.Routing.RequestTimeout)
	set(&opts.StreamIdleTimeout, c.Routing.StreamIdleTimeout)
	return opts
}

// validLevel reports whether level is a log level slog knows, or empty.
func validLevel(level string) bool {
	if level == "" {
		return true
	}
	var parsed slog.Level
	return parsed.UnmarshalText([]byte(level)) == nil
}
