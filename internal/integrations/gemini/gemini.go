// Package gemini adapts Google's Gemini API (generateContent) to the
// provider port. Text messages, sampling options and the reasoning level
// cross the boundary; thought parts are dropped from the answer but their
// tokens are counted as output, because Gemini bills them as output.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	// Type is the provider type that selects this adapter in config.
	Type = "gemini"
	// DefaultBaseURL is used when the config leaves base_url empty.
	DefaultBaseURL = "https://generativelanguage.googleapis.com"

	apiKeyHeader = "X-Goog-Api-Key" //nolint:gosec // a header name, not a credential
	// maxResponseBytes bounds how much of a response body is read.
	maxResponseBytes = 10 << 20
	// maxErrorBytes bounds how much of an error body is read.
	maxErrorBytes = 64 << 10
)

var (
	// ErrMissingAPIKey reports a Gemini config without an API key.
	ErrMissingAPIKey = errors.New("gemini needs an api key")
	// errAPI is wrapped by every error response from Gemini.
	errAPI = errors.New("gemini api error")
)

var _ provider.Provider = (*Client)(nil)

// Client calls one Gemini API key; two keys are two clients.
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

// Register adds the gemini type to factory.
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

// Chat calls generateContent and waits for the whole answer.
func (c *Client) Chat(ctx context.Context, request chat.Request) (chat.Response, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	response, err := c.post(ctx, request.Model, toWire(request))
	if err != nil {
		return chat.Response{}, err
	}
	defer func() { _ = response.Body.Close() }() // nothing to do if closing a read body fails
	if response.StatusCode != http.StatusOK {
		return chat.Response{}, c.statusError(response)
	}
	var body generateResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxResponseBytes)).Decode(&body); err != nil {
		return chat.Response{}, provider.Classify(c.name, fmt.Errorf("decode response: %w", err))
	}
	return fromWire(body, request.Model), nil
}

// Stream is not implemented until Phase 2.
func (c *Client) Stream(context.Context, chat.Request) (<-chan chat.Chunk, error) {
	return nil, provider.ErrStreamingUnsupported
}

// post sends body to the model's generateContent endpoint.
func (c *Client) post(ctx context.Context, model string, body generateRequest) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, provider.Classify(c.name, fmt.Errorf("encode request: %w", err))
	}
	endpoint := c.baseURL + "/v1beta/models/" + url.PathEscape(model) + ":generateContent"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, provider.Classify(c.name, fmt.Errorf("build request: %w", err))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(apiKeyHeader, c.apiKey.Reveal())
	response, err := c.http.Do(request)
	if err != nil {
		return nil, provider.Classify(c.name, err)
	}
	return response, nil
}

// statusError turns a non-200 response into a *provider.Error, keeping
// Gemini's status and message and the wait it asked for: RetryInfo first,
// then the Retry-After header.
func (c *Client) statusError(response *http.Response) error {
	var body errorResponse
	// A body that isn't JSON (e.g. from a proxy) still leaves the status.
	_ = json.NewDecoder(io.LimitReader(response.Body, maxErrorBytes)).Decode(&body)
	detail := body.Error.Status
	if detail == "" {
		detail = http.StatusText(response.StatusCode)
	}
	if body.Error.Message != "" {
		detail += ": " + body.Error.Message
	}
	retryAfter := body.retryDelay()
	if retryAfter == 0 {
		retryAfter = provider.ParseRetryAfter(response.Header.Get("Retry-After"), c.now())
	}
	return &provider.Error{
		Provider:   c.name,
		Status:     response.StatusCode,
		Retryable:  provider.RetryableStatus(response.StatusCode),
		RetryAfter: retryAfter,
		Err:        fmt.Errorf("%w: %s", errAPI, detail),
	}
}
