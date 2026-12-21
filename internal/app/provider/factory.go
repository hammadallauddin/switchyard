package provider

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hammadallauddin/switchyard/internal/platform"
)

// ErrUnknownType reports a provider config whose type has no registered
// constructor.
var ErrUnknownType = errors.New("unknown provider type")

// Config describes one provider instance, as written in the gateway's YAML.
// Two instances may share a type, e.g. two Gemini keys.
type Config struct {
	Name    string          // instance name that routes refer to, e.g. "gemini-primary"
	Type    string          // registered adapter type, e.g. "gemini"
	BaseURL string          // empty means the adapter's default endpoint
	APIKey  platform.Secret // empty when the provider needs no key
	Timeout time.Duration   // the most one call may take; zero leaves it to the caller's context
}

// Constructor builds a provider from its config. Every provider shares the
// given HTTP client, so connection pooling is configured once.
type Constructor func(config Config, client *http.Client) (Provider, error)

// Factory builds providers by type, so adding a provider means registering
// a constructor, not changing the code that uses providers.
type Factory struct {
	constructors map[string]Constructor
}

// NewFactory returns a factory with no types registered.
func NewFactory() *Factory {
	return &Factory{constructors: make(map[string]Constructor)}
}

// Register adds the constructor for a provider type. It panics if the type is
// already registered, because that is a wiring mistake caught at startup.
func (f *Factory) Register(providerType string, constructor Constructor) {
	if _, exists := f.constructors[providerType]; exists {
		panic(fmt.Sprintf("provider type %q registered twice", providerType))
	}
	f.constructors[providerType] = constructor
}

// Build creates the provider instance described by config. An unregistered
// type returns an error wrapping ErrUnknownType.
func (f *Factory) Build(config Config, client *http.Client) (Provider, error) {
	constructor, ok := f.constructors[config.Type]
	if !ok {
		return nil, fmt.Errorf("provider %s: type %q: %w", config.Name, config.Type, ErrUnknownType)
	}
	built, err := constructor(config, client)
	if err != nil {
		return nil, fmt.Errorf("build provider %s: %w", config.Name, err)
	}
	return built, nil
}
