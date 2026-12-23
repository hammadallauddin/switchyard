package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"net/url"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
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
	// defaultIdleTimeout closes keep-alive connections left idle this long.
	defaultIdleTimeout = 120 * time.Second
	// defaultReadHeaderTimeout bounds slow clients when the config sets
	// none; there is no write timeout, so slow streams are not cut.
	defaultReadHeaderTimeout = 5 * time.Second
	// defaultMaxOutputTokens caps an answer when a route entry sets no limit.
	defaultMaxOutputTokens = 2048
	// defaultMaxConns sizes the database pool when the config does not.
	defaultMaxConns = 10
	// defaultTopicPartitions and defaultTopicReplicas shape the event topic
	// when the config does not.
	defaultTopicPartitions = 3
	defaultTopicReplicas   = 1
)

var (
	errInvalidCIDR      = errors.New("is not a CIDR, like 10.0.0.0/8")
	errInvalidPort      = errors.New("server.port must be between 1 and 65535")
	errInvalidDebugPort = errors.New("server.debug_port must be 0 (off) or a port other than server.port")
	errInvalidURL       = errors.New("must be an absolute http or https URL")
	errNegativeDrain    = errors.New("server.drain_timeout must not be negative")
	errNegativeHeader   = errors.New("server.read_header_timeout must not be negative")
	errNegativeIdle     = errors.New("server.idle_timeout must not be negative")
	errNegativeDelay    = errors.New("server.shutdown_delay must not be negative")
	errMissingName      = errors.New("service.name is required")
	errInvalidLevel     = errors.New("log.level must be debug, info, warn or error")
	errUnexpectedArgs   = errors.New("unexpected arguments")
	errNoProviderName   = errors.New("name is required")
	errDuplicateName    = errors.New("is defined twice")
	errUnknownProvider  = errors.New("is not in providers")
	errNegativeSetting  = errors.New("must not be negative")
	errRequired         = errors.New("is required when controlplane.enabled is true")
	errPoolSize         = errors.New("database.min_conns must not exceed database.max_conns")
)

// config is configuration-<profile>.yaml: every setting of the service,
// one block per concern.
type config struct {
	source    string           // the file loaded, logged at startup; not read from YAML
	Service   serviceConfig    `yaml:"service"`
	Log       logConfig        `yaml:"log"`
	Telemetry telemetryConfig  `yaml:"telemetry"`
	Server    serverConfig     `yaml:"server"`
	Providers []providerConfig `yaml:"providers"`
	Routing   routingConfig    `yaml:"routing"`
	Model     modelConfig      `yaml:"model"`
	// The control plane (teams, API keys, the admin API) and the resources
	// it needs; all unused while controlplane.enabled is false.
	ControlPlane controlPlaneConfig `yaml:"controlplane"`
	Ledger       ledgerConfig       `yaml:"ledger"`
	Database     databaseConfig     `yaml:"database"`
	Kafka        kafkaConfig        `yaml:"kafka"`
	Valkey       valkeyConfig       `yaml:"valkey"`
}

// controlPlaneConfig turns the control plane on and tunes its outbox relay.
type controlPlaneConfig struct {
	Enabled bool `yaml:"enabled"`
	// AdminTokenVar names the env var holding the admin token (32+ characters).
	AdminTokenVar string `yaml:"admin_token_env"`
	// AdminMaxFailures is the bad admin tokens a client IP may send per
	// minute before it is locked out; zero uses 5.
	AdminMaxFailures int `yaml:"admin_max_failures"`
	// OutboxInterval is the relay's pause when the outbox is empty; zero uses 1s.
	OutboxInterval time.Duration `yaml:"outbox_interval"`
	// OutboxBatchSize is the events relayed per transaction; zero uses 100.
	OutboxBatchSize int `yaml:"outbox_batch_size"`
	// KeysPollInterval is how often the gateway reloads its keys without a
	// change event from Kafka; zero uses 30s.
	KeysPollInterval time.Duration `yaml:"keys_poll_interval"`
	// GatewayReplicas is how many replicas share each team's budget while
	// Valkey is down: each may spend 1/GatewayReplicas of what was left.
	// Zero uses 1.
	GatewayReplicas int `yaml:"gateway_replicas"`
}

// ledgerConfig tunes the ledger, which runs with the control plane.
type ledgerConfig struct {
	Retention retentionConfig `yaml:"retention"`
}

// retentionConfig is how long the ledger keeps raw usage events; the daily
// totals are kept for good.
type retentionConfig struct {
	Keep      time.Duration `yaml:"keep"`       // zero uses 90 days (2160h)
	Every     time.Duration `yaml:"every"`      // how often old events are deleted; zero uses 24h
	BatchSize int           `yaml:"batch_size"` // events deleted per statement; zero uses 5000
}

// databaseConfig is the PostgreSQL pool. The DSN, which holds the password,
// comes from the env var dsn_env names.
type databaseConfig struct {
	DSNVar   string `yaml:"dsn_env"`
	MaxConns int32  `yaml:"max_conns"` // zero uses defaultMaxConns
	MinConns int32  `yaml:"min_conns"` // connections kept open when idle
	Migrate  bool   `yaml:"migrate"`   // apply new migrations at startup
}

// kafkaConfig is where events are published.
type kafkaConfig struct {
	Brokers         []string `yaml:"brokers"`
	TopicPartitions int32    `yaml:"topic_partitions"` // zero uses defaultTopicPartitions
	TopicReplicas   int16    `yaml:"topic_replicas"`   // zero uses defaultTopicReplicas
}

// valkeyConfig is where the gateway keeps its shared counters (rate limit
// buckets). The password comes from the env var password_env names.
type valkeyConfig struct {
	Addr        string `yaml:"addr"`         // host:port
	Username    string `yaml:"username"`     // ACL user; empty for the default user
	PasswordVar string `yaml:"password_env"` // env var holding the password
}

// serviceConfig identifies the service in logs (and later metrics and traces).
type serviceConfig struct {
	Name string `yaml:"name"`
}

// telemetryConfig is where traces and logs are sent, over OTLP/HTTP. An
// empty URL turns that signal off; metrics are scraped from /metrics.
type telemetryConfig struct {
	TracesURL string `yaml:"traces_url"` // e.g. http://tempo:4318/v1/traces
	LogsURL   string `yaml:"logs_url"`   // e.g. http://loki:3100/otlp/v1/logs
}

// endpoints is the telemetry block as the platform takes it.
func (t telemetryConfig) endpoints() platform.TelemetryEndpoints {
	return platform.TelemetryEndpoints{Traces: t.TracesURL, Logs: t.LogsURL}
}

// validate checks each URL set is absolute http(s).
func (t telemetryConfig) validate() []error {
	var errs []error
	for _, setting := range []struct{ key, value string }{
		{"telemetry.traces_url", t.TracesURL}, {"telemetry.logs_url", t.LogsURL},
	} {
		key, value := setting.key, setting.value
		if value == "" {
			continue
		}
		if u, err := url.Parse(value); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s %q: %w", key, value, errInvalidURL))
		}
	}
	return errs
}

// logConfig is the logging block.
type logConfig struct {
	Level string `yaml:"level"` // debug, info, warn or error; empty means info
}

// serverConfig is the HTTP server block.
type serverConfig struct {
	Port int `yaml:"port"` // TCP port, on every interface
	// DebugPort serves pprof, reachable only inside the network (never
	// published); zero turns it off.
	DebugPort         int           `yaml:"debug_port"`
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"` // zero uses defaultReadHeaderTimeout
	IdleTimeout       time.Duration `yaml:"idle_timeout"`        // zero uses defaultIdleTimeout
	ShutdownDelay     time.Duration `yaml:"shutdown_delay"`      // not ready, still serving, before the drain
	DrainTimeout      time.Duration `yaml:"drain_timeout"`       // zero uses defaultDrainTimeout
	// TrustedProxies are the CIDRs of proxies in front of the service (the
	// nginx edge); from them, X-Real-IP names the client. Empty: none.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// trustedProxies parses TrustedProxies; validate has checked them.
func (s serverConfig) trustedProxies() []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(s.TrustedProxies))
	for _, cidr := range s.TrustedProxies {
		if prefix, err := netip.ParsePrefix(cidr); err == nil {
			prefixes = append(prefixes, prefix.Masked())
		}
	}
	return prefixes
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
	// The model's price in US dollars per million tokens; zero for a free tier.
	InputUSDPer1M  float64 `yaml:"input_usd_per_1m"`
	OutputUSDPer1M float64 `yaml:"output_usd_per_1m"`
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
	cfg = cfg.withDefaults()
	if err := cfg.validate(); err != nil {
		return config{}, fmt.Errorf("invalid config %s: %w", *path, err)
	}
	return cfg, nil
}

// withDefaults returns c with the settings the file left at zero filled in.
func (c config) withDefaults() config {
	if c.Server.DrainTimeout == 0 {
		c.Server.DrainTimeout = defaultDrainTimeout
	}
	if c.Server.IdleTimeout == 0 {
		c.Server.IdleTimeout = defaultIdleTimeout
	}
	if c.Server.ReadHeaderTimeout == 0 {
		c.Server.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
	if c.Database.MaxConns == 0 {
		c.Database.MaxConns = defaultMaxConns
	}
	if c.Kafka.TopicPartitions == 0 {
		c.Kafka.TopicPartitions = defaultTopicPartitions
	}
	if c.Kafka.TopicReplicas == 0 {
		c.Kafka.TopicReplicas = defaultTopicReplicas
	}
	for i := range c.Model.Chain {
		if c.Model.Chain[i].MaxOutputTokens == 0 {
			c.Model.Chain[i].MaxOutputTokens = defaultMaxOutputTokens
		}
	}
	return c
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
	errs = append(errs, c.Server.validate()...)
	errs = append(errs, c.Telemetry.validate()...)
	if c.Routing.Retries != nil && *c.Routing.Retries < 0 {
		errs = append(errs, fmt.Errorf("routing.retries %w", errNegativeSetting))
	}
	if c.Database.MinConns > c.Database.MaxConns {
		errs = append(errs, errPoolSize)
	}
	errs = append(errs, c.validateControlPlane()...)
	errs = append(errs, c.Ledger.Retention.validate()...)
	return errors.Join(append(errs, c.validateProvidersAndModel()...)...)
}

// validateControlPlane checks the control plane has what it needs.
func (c config) validateControlPlane() []error {
	if !c.ControlPlane.Enabled {
		return nil
	}
	var errs []error
	required := map[string]bool{
		"controlplane.admin_token_env": c.ControlPlane.AdminTokenVar != "",
		"database.dsn_env":             c.Database.DSNVar != "",
		"kafka.brokers":                len(c.Kafka.Brokers) > 0,
		"valkey.addr":                  c.Valkey.Addr != "",
		"valkey.password_env":          c.Valkey.PasswordVar != "",
	}
	for _, name := range []string{
		"controlplane.admin_token_env", "database.dsn_env", "kafka.brokers", "valkey.addr", "valkey.password_env",
	} {
		if !required[name] {
			errs = append(errs, fmt.Errorf("%s %w", name, errRequired))
		}
	}
	return errs
}

// validate reports every negative setting in the retention block.
func (r retentionConfig) validate() []error {
	var errs []error
	for name, negative := range map[string]bool{
		"keep": r.Keep < 0, "every": r.Every < 0, "batch_size": r.BatchSize < 0,
	} {
		if negative {
			errs = append(errs, fmt.Errorf("ledger.retention.%s %w", name, errNegativeSetting))
		}
	}
	return errs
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

// route returns the model chain as the route every request takes.
func (c config) route() policy.Route {
	route := policy.Route{Alias: "model", AttemptTimeout: c.Model.AttemptTimeout}
	for _, entry := range c.Model.Chain {
		route.Entries = append(route.Entries, policy.Entry{
			Provider: entry.Provider, Model: entry.Model, MaxOutputTokens: entry.MaxOutputTokens,
			Reasoning: chat.Reasoning(entry.Reasoning),
			Price: budget.Price{
				InputPer1M: usdToMicros(entry.InputUSDPer1M), OutputPer1M: usdToMicros(entry.OutputUSDPer1M),
			},
		})
	}
	return route
}

// usdToMicros converts a dollar amount from the config to micro-dollars.
func usdToMicros(usd float64) budget.Micros {
	return budget.Micros(math.Round(usd * budget.MicrosPerUSD))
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

// validate reports every invalid setting in the server block.
func (s serverConfig) validate() []error {
	var errs []error
	if s.Port < 1 || s.Port > maxPort {
		errs = append(errs, errInvalidPort)
	}
	if s.DebugPort < 0 || s.DebugPort > maxPort || s.DebugPort == s.Port {
		errs = append(errs, errInvalidDebugPort)
	}
	negative := []struct {
		value time.Duration
		err   error
	}{
		{s.DrainTimeout, errNegativeDrain},
		{s.IdleTimeout, errNegativeIdle},
		{s.ShutdownDelay, errNegativeDelay},
		{s.ReadHeaderTimeout, errNegativeHeader},
	}
	for _, setting := range negative {
		if setting.value < 0 {
			errs = append(errs, setting.err)
		}
	}
	for _, cidr := range s.TrustedProxies {
		if _, err := netip.ParsePrefix(cidr); err != nil {
			errs = append(errs, fmt.Errorf("server.trusted_proxies %q: %w", cidr, errInvalidCIDR))
		}
	}
	return errs
}

// validLevel reports whether level is a log level slog knows, or empty.
func validLevel(level string) bool {
	if level == "" {
		return true
	}
	var parsed slog.Level
	return parsed.UnmarshalText([]byte(level)) == nil
}
