package rest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/infra/sse"
)

const (
	// maxBodyBytes caps a chat request body.
	maxBodyBytes = 4 << 20
	// headerProvider names the provider instance that answered.
	headerProvider = "X-Switchyard-Provider"
	// completionIDPrefix starts every completion ID, as OpenAI's do.
	completionIDPrefix = "chatcmpl-"
	roleAssistant      = "assistant"
)

// completer sends a request along a route; routing.Router is one.
type completer interface {
	Chat(ctx context.Context, route policy.Route, request chat.Request) (routing.Result, error)
	Stream(ctx context.Context, route policy.Route, request chat.Request) (routing.Stream, error)
}

// ChatController handles the OpenAI-compatible chat endpoint: it decodes
// the request, calls the router and writes the response. Every request
// uses the one configured model chain; the model a client names is
// ignored. The answer names the model that answered, and the
// X-Switchyard-Provider header the provider instance.
type ChatController struct {
	router completer
	route  policy.Route
	log    *slog.Logger
}

// NewChatController returns the chat controller, sending every request
// along route.
func NewChatController(router completer, route policy.Route, log *slog.Logger) *ChatController {
	return &ChatController{router: router, route: route, log: log}
}

// chatCompletions answers POST /v1/chat/completions, streamed or not.
//
//	@Summary		Create a chat completion
//	@Description	The configured model chain answers; "model" is ignored.
//	@Description	stream=true answers with ChatCompletionChunk events, ending in [DONE].
//	@Tags			chat
//	@Accept			json
//	@Produce		json
//	@Produce		text/event-stream
//	@Param			request	body		completionRequest	true	"the conversation"
//	@Success		200		{object}	completionResponse
//	@Header			200		{string}	X-Switchyard-Provider	"provider that answered"
//	@Header			200		{string}	X-Request-ID			"request ID"
//	@Security		TeamKey
//	@Failure		400	{object}	errorBody	"invalid request"
//	@Failure		401	{object}	errorBody	"missing, unknown, revoked or expired API key"
//	@Failure		413	{object}	errorBody	"body over 4 MiB"
//	@Failure		429	{object}	errorBody	"the team's rate limit is used up; see Retry-After"
//	@Failure		502	{object}	errorBody	"every provider failed"
//	@Failure		503	{object}	errorBody	"the gateway has not loaded its keys yet"
//	@Router			/v1/chat/completions [post]
func (c *ChatController) chatCompletions(w http.ResponseWriter, r *http.Request) {
	var body completionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&body); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			writeError(w, http.StatusRequestEntityTooLarge, codeRequestTooLarge, "request body is larger than 4 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "request body is not valid JSON: "+err.Error())
		return
	}
	request, err := body.toChat()
	if err == nil {
		err = request.Validate()
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	if body.Stream {
		c.stream(w, r, request)
		return
	}
	result, err := c.router.Chat(r.Context(), c.route, request)
	if err != nil {
		c.routeFailed(w, r, err)
		return
	}
	w.Header().Set(headerProvider, result.Provider)
	writeJSON(w, http.StatusOK, completionResponse{
		ID:      newCompletionID(),
		Object:  objectCompletion,
		Created: time.Now().Unix(),
		Model:   result.Model,
		Choices: []wireChoice{{
			Message:      &wireAnswer{Role: roleAssistant, Content: result.Response.Content},
			FinishReason: finishReason(result.Response.FinishReason),
		}},
		Usage: toWireUsage(result.Response.Usage),
	})
}

// stream answers with server-sent events. Once the first chunk is sent the
// provider is fixed; a later failure is sent as an error event.
func (c *ChatController) stream(w http.ResponseWriter, r *http.Request, request chat.Request) {
	events, err := sse.NewWriter(w)
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "streaming is not available")
		return
	}
	stream, err := c.router.Stream(r.Context(), c.route, request)
	if err != nil {
		w.Header().Del("Content-Type")
		c.routeFailed(w, r, err)
		return
	}
	w.Header().Set(headerProvider, stream.Provider)
	w.WriteHeader(http.StatusOK)
	id, created := newCompletionID(), time.Now().Unix()
	role := roleAssistant // sent once, on the first chunk
	for chunk := range stream.Chunks {
		if chunk.Err != nil {
			c.log.LogAttrs(r.Context(), slog.LevelWarn, "stream failed after it started",
				slog.String("provider", stream.Provider), slog.String("model", stream.Model), slog.Any("error", chunk.Err))
			_ = events.Data(errorBody{Error: wireError{
				Message: "the provider failed mid-answer", Type: typeUpstream, Code: codeUpstreamError,
			}})
			_ = events.Done()
			return
		}
		out := chunkResponse{
			ID: id, Object: objectChunk, Created: created, Model: stream.Model,
			Choices: []wireChoice{{
				Delta:        &wireAnswer{Role: role, Content: chunk.Delta},
				FinishReason: finishReason(chunk.FinishReason),
			}},
		}
		role = ""
		if chunk.Usage != nil {
			out.Usage = new(toWireUsage(*chunk.Usage))
		}
		if events.Data(out) != nil {
			return // the client left; returning cancels the upstream call
		}
		if chunk.FinishReason != "" {
			_ = events.Done()
			return
		}
	}
}

// routeFailed logs a failed request and answers the client.
func (c *ChatController) routeFailed(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // the client left; there is no one to answer
	}
	c.log.LogAttrs(r.Context(), slog.LevelWarn, "route failed", slog.Any("error", err))
	writeRouteError(w, err)
}

func newCompletionID() string {
	return completionIDPrefix + rand.Text()
}
