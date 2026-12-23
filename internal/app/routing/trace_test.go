package routing_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// traced returns router options that record spans, and the recorder.
func traced(opts routing.Options) (routing.Options, *tracetest.SpanRecorder, trace.Tracer) {
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	opts.Tracer = tracer
	return opts, recorder, tracer
}

func attributes(span sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	values := map[attribute.Key]attribute.Value{}
	for _, kv := range span.Attributes() {
		values[kv.Key] = kv.Value
	}
	return values
}

func TestRouter_TracesEachAttempt(t *testing.T) {
	t.Parallel()
	opts, recorder, tracer := traced(routing.DefaultOptions())
	first := &fake{name: primary, chat: fails(status(primary, http.StatusServiceUnavailable))}
	second := &fake{name: secondary, chat: func(context.Context, int) (chat.Response, error) {
		usage := chat.Usage{PromptTokens: 7, CompletionTokens: 3}
		return chat.Response{ID: "resp-1", Model: "served-model", Usage: usage}, nil
	}}
	router, _ := newRouter(t, opts, first, second)
	ctx, parent := tracer.Start(t.Context(), "request")

	_, err := router.Chat(ctx, route(primary, secondary), request())
	parent.End()
	require.NoError(t, err)

	spans := recorder.Ended()
	require.Len(t, spans, 4, "two tries of the first entry, one of the second, and the request")
	for _, span := range spans[:3] {
		assert.Equal(t, parent.SpanContext().SpanID(), span.Parent().SpanID(), "attempts are children of the request")
		assert.Equal(t, trace.SpanKindClient, span.SpanKind())
	}
	failed, retried, served := attributes(spans[0]), attributes(spans[1]), attributes(spans[2])
	assert.Equal(t, "chat "+primary+"-model", spans[0].Name())
	assert.Equal(t, codes.Error, spans[0].Status().Code)
	assert.Equal(t, "503", failed["error.type"].AsString())
	assert.Equal(t, primary, failed["switchyard.provider"].AsString())
	assert.Equal(t, int64(0), failed["switchyard.retry"].AsInt64())
	assert.Equal(t, int64(1), retried["switchyard.retry"].AsInt64())
	assert.Equal(t, codes.Unset, spans[2].Status().Code)
	assert.Equal(t, "chat", served["gen_ai.operation.name"].AsString())
	assert.Equal(t, secondary+"-model", served["gen_ai.request.model"].AsString())
	assert.Equal(t, "served-model", served["gen_ai.response.model"].AsString())
	assert.Equal(t, "resp-1", served["gen_ai.response.id"].AsString())
	assert.Equal(t, int64(7), served["gen_ai.usage.input_tokens"].AsInt64())
	assert.Equal(t, int64(3), served["gen_ai.usage.output_tokens"].AsInt64())
}

func TestRouter_NotesSkippedProvidersOnTheRequest(t *testing.T) {
	t.Parallel()
	opts, recorder, tracer := traced(routing.DefaultOptions())
	router, _ := newRouter(t, opts, &fake{name: secondary, chat: answers})
	ctx, parent := tracer.Start(t.Context(), "request")

	_, err := router.Chat(ctx, route("ghost", secondary), request())
	parent.End()
	require.NoError(t, err)

	spans := recorder.Ended()
	require.Len(t, spans, 2, "no span for a provider that was never called")
	events := spans[1].Events()
	require.Len(t, events, 1)
	assert.Equal(t, "provider skipped", events[0].Name)
	assert.Contains(t, events[0].Attributes, attribute.String("switchyard.provider", "ghost"))
}

func TestRouter_MarksATimedOutAttempt(t *testing.T) {
	t.Parallel()
	opts, recorder, _ := traced(routing.DefaultOptions())
	opts.Retries = 0
	router, _ := newRouter(t, opts, &fake{name: primary, chat: hangs})

	quick := route(primary)
	quick.AttemptTimeout = 10 * time.Millisecond

	_, err := router.Chat(t.Context(), quick, request())
	require.Error(t, err)
	require.Len(t, recorder.Ended(), 1)
	assert.Equal(t, "timeout", attributes(recorder.Ended()[0])["error.type"].AsString())
}
