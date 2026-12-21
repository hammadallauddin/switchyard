// Package anthropic adapts Anthropic's Messages API to the provider port.
// System messages become the top-level system field, the reasoning level
// becomes output_config.effort, and max_tokens is always sent because the
// API requires it. It speaks API version 2026-10-21, which rejects
// temperature and top_p, so those are not sent.
package anthropic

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
	// Type is the provider type that selects this adapter in config.
	Type = "anthropic"
	// DefaultBaseURL is used when the config leaves base_url empty.
	DefaultBaseURL = "https://api.anthropic.com"

	apiVersion   = "2026-10-21"
	apiKeyHeader = "X-Api-Key" //nolint:gosec // a header name, not a credential
	messagesPath = "/v1/messages"
	// maxResponseBytes bounds how much of a response body is read.
	maxResponseBytes = 10 << 20
	// maxErrorBytes bounds how much of an error body is read.
	maxErrorBytes = 64 << 10
)

var (
	// ErrMissingAPIKey reports an Anthropic config without an API key.
	ErrMissingAPIKey = errors.New("anthropic needs an api key")
	// errAPI is wrapped by every error response from Anthropic.
	errAPI = errors.New("anthropic api error")
)

var _ provider.Provider = (*Client)(nil)

// Client calls one Anthropic API key; two keys are two clients.
type Client struct {
	name    string
	baseURL string
	apiKey  platform.Secret
	timeout time.Duration
	http    *http.Client
	now     func() time.Time
}

// New builds a client from config. The API key is required.
func New(config provider.Config, client *http.Client) (*Client, error) {
	if config.APIKey.Reveal() == "" {
		return nil, ErrMissingAPIKey
	}
	baseURL := strings.TrimRight(config.BaseURL, "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		name:    config.Name,
		baseURL: baseURL,
		apiKey:  config.APIKey,
		timeout: config.Timeout,
		http:    client,
		now:     time.Now,
	}, nil
}

// Register adds the anthropic type to factory.
func Register(factory *provider.Factory) {
	factory.Register(Type, func(config provider.Config, client *http.Client) (provider.Provider, error) {
		built, err := New(config, client)
		if err != nil {
			return nil, err // not built, so no typed-nil *Client inside the interface
		}
		return built, nil
	})
}

// Name is the instance name from config.
func (c *Client) Name() string { return c.name }

// Chat calls the Messages API and waits for the whole answer.
func (c *Client) Chat(ctx context.Context, request chat.Request) (chat.Response, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	response, err := c.post(ctx, toWire(request))
	if err != nil {
		return chat.Response{}, err
	}
	defer func() { _ = response.Body.Close() }() // nothing to do if closing a read body fails
	if response.StatusCode != http.StatusOK {
		return chat.Response{}, c.statusError(response)
	}
	var body messageResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxResponseBytes)).Decode(&body); err != nil {
		return chat.Response{}, provider.Classify(c.name, fmt.Errorf("decode response: %w", err))
	}
	return fromWire(body, request.Model), nil
}

// Stream is added with the streaming support.
func (c *Client) Stream(context.Context, chat.Request) (<-chan chat.Chunk, error) {
	return nil, provider.ErrStreamingUnsupported
}

// post sends body to the Messages endpoint.
func (c *Client) post(ctx context.Context, body messageRequest) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, provider.Classify(c.name, fmt.Errorf("encode request: %w", err))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+messagesPath, bytes.NewReader(encoded))
	if err != nil {
		return nil, provider.Classify(c.name, fmt.Errorf("build request: %w", err))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Anthropic-Version", apiVersion)
	request.Header.Set(apiKeyHeader, c.apiKey.Reveal())
	response, err := c.http.Do(request)
	if err != nil {
		return nil, provider.Classify(c.name, err)
	}
	return response, nil
}

// statusError turns a non-200 response into a *provider.Error with the
// error type and message and the Retry-After wait. 529 (overloaded) is a
// 5xx, so it is retryable.
func (c *Client) statusError(response *http.Response) error {
	var body errorResponse
	// A body that isn't JSON (e.g. from a proxy) still leaves the status.
	_ = json.NewDecoder(io.LimitReader(response.Body, maxErrorBytes)).Decode(&body)
	return &provider.Error{
		Provider:   c.name,
		Status:     response.StatusCode,
		Retryable:  provider.RetryableStatus(response.StatusCode),
		RetryAfter: provider.ParseRetryAfter(response.Header.Get("Retry-After"), c.now()),
		Err:        fmt.Errorf("%w: %s", errAPI, body.Error.detail(http.StatusText(response.StatusCode))),
	}
}
