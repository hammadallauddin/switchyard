// Package openaicompat adapts OpenAI's Chat Completions API, and any server
// that speaks it (Ollama, vLLM, LM Studio), to the provider port. Text
// messages and sampling options cross the boundary; the reasoning level is
// sent to OpenAI only. Tool calls and other content types are out of scope.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	// TypeOpenAI selects OpenAI itself: a key is required and the base URL
	// defaults to DefaultOpenAIBaseURL.
	TypeOpenAI = "openai"
	// TypeCompatible selects any other server that speaks the API: the base
	// URL is required and the key optional.
	TypeCompatible = "openai_compatible"
	// DefaultOpenAIBaseURL is OpenAI's API root.
	DefaultOpenAIBaseURL = "https://api.openai.com/v1"

	completionsPath = "/chat/completions"
	// maxResponseBytes bounds how much of a response body is read.
	maxResponseBytes = 10 << 20
	// maxErrorBytes bounds how much of an error body is read.
	maxErrorBytes = 64 << 10
)

var (
	// ErrMissingAPIKey reports an openai config without an API key.
	ErrMissingAPIKey = errors.New("openai needs an api key")
	// ErrMissingBaseURL reports an openai_compatible config without a base URL.
	ErrMissingBaseURL = errors.New("openai_compatible needs a base url")
	// errAPI is wrapped by every error response.
	errAPI = errors.New("openai api error")
)

var _ provider.Provider = (*Client)(nil)

// Client calls one OpenAI-compatible endpoint.
type Client struct {
	name    string
	openAI  bool // true for TypeOpenAI, which gets OpenAI-only fields
	baseURL string
	apiKey  platform.Secret
	timeout time.Duration
	http    *http.Client
	now     func() time.Time
}

// New builds a client for a TypeOpenAI or TypeCompatible config.
func New(config provider.Config, client *http.Client) (*Client, error) {
	baseURL := strings.TrimRight(config.BaseURL, "/")
	switch config.Type {
	case TypeOpenAI:
		if config.APIKey.Reveal() == "" {
			return nil, ErrMissingAPIKey
		}
		if baseURL == "" {
			baseURL = DefaultOpenAIBaseURL
		}
	case TypeCompatible:
		if baseURL == "" {
			return nil, ErrMissingBaseURL
		}
	default:
		return nil, fmt.Errorf("openaicompat: type %q: %w", config.Type, provider.ErrUnknownType)
	}
	return &Client{
		name:    config.Name,
		openAI:  config.Type == TypeOpenAI,
		baseURL: baseURL,
		apiKey:  config.APIKey,
		timeout: config.Timeout,
		http:    client,
		now:     time.Now,
	}, nil
}

// Register adds the openai and openai_compatible types to factory.
func Register(factory *provider.Factory) {
	build := func(config provider.Config, client *http.Client) (provider.Provider, error) {
		built, err := New(config, client)
		if err != nil {
			return nil, err // not built, so no typed-nil *Client inside the interface
		}
		return built, nil
	}
	factory.Register(TypeOpenAI, build)
	factory.Register(TypeCompatible, build)
}

// Name is the instance name from config.
func (c *Client) Name() string { return c.name }

// Chat calls /chat/completions and waits for the whole answer.
func (c *Client) Chat(ctx context.Context, request chat.Request) (chat.Response, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	response, err := c.send(ctx, toWire(request, c.openAI))
	if err != nil {
		return chat.Response{}, err
	}
	defer func() { _ = response.Body.Close() }() // nothing to do if closing a read body fails
	if response.StatusCode != http.StatusOK {
		return chat.Response{}, c.statusError(response)
	}
	var body chatResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxResponseBytes)).Decode(&body); err != nil {
		return chat.Response{}, provider.Classify(c.name, fmt.Errorf("decode response: %w", err))
	}
	return fromWire(body, request.Model), nil
}

// Stream is not implemented until Phase 2.
func (c *Client) Stream(context.Context, chat.Request) (<-chan chat.Chunk, error) {
	return nil, provider.ErrStreamingUnsupported
}

// send posts body to /chat/completions, with a bearer token only when a key
// is configured (local servers usually have none).
func (c *Client) send(ctx context.Context, body chatRequest) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, provider.Classify(c.name, fmt.Errorf("encode request: %w", err))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+completionsPath, bytes.NewReader(encoded))
	if err != nil {
		return nil, provider.Classify(c.name, fmt.Errorf("build request: %w", err))
	}
	request.Header.Set("Content-Type", "application/json")
	if key := c.apiKey.Reveal(); key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, provider.Classify(c.name, err)
	}
	return response, nil
}

// statusError turns a non-200 response into a *provider.Error with the
// server's error type and message and the Retry-After wait.
func (c *Client) statusError(response *http.Response) error {
	var body errorResponse
	// A body that isn't JSON (e.g. from a proxy) still leaves the status.
	_ = json.NewDecoder(io.LimitReader(response.Body, maxErrorBytes)).Decode(&body)
	detail := body.Error.Type
	if detail == "" {
		detail = http.StatusText(response.StatusCode)
	}
	if body.Error.Message != "" {
		detail += ": " + body.Error.Message
	}
	return &provider.Error{
		Provider:   c.name,
		Status:     response.StatusCode,
		Retryable:  provider.RetryableStatus(response.StatusCode),
		RetryAfter: provider.ParseRetryAfter(response.Header.Get("Retry-After"), c.now()),
		Err:        fmt.Errorf("%w: %s", errAPI, detail),
	}
}
