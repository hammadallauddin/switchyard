package routing

import (
	"context"
	"errors"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
)

// Span attributes of a provider attempt. The OpenTelemetry GenAI
// conventions are still in development, so their keys are not in the
// stable semconv package; switchyard.provider names the instance.
const (
	attrOperation    = attribute.Key("gen_ai.operation.name")
	attrRequestModel = attribute.Key("gen_ai.request.model")
	attrResponseID   = attribute.Key("gen_ai.response.id")
	attrResponseMdl  = attribute.Key("gen_ai.response.model")
	attrInputTokens  = attribute.Key("gen_ai.usage.input_tokens")
	attrOutputTokens = attribute.Key("gen_ai.usage.output_tokens")
	attrErrorType    = attribute.Key("error.type")
	attrProvider     = attribute.Key("switchyard.provider")
	attrRetry        = attribute.Key("switchyard.retry")
	attrSkipReason   = attribute.Key("switchyard.skip_reason")
	operationChat    = "chat"
	errorTypeTimeout = "timeout"
	errorTypeOther   = "_OTHER"
)

// startAttempt starts the client span of one call to a provider instance.
// The span holds no prompt or completion, only what routed the call.
func (r *Router) startAttempt(ctx context.Context, entry policy.Entry, try int) (context.Context, trace.Span) {
	return r.opts.Tracer.Start(ctx, operationChat+" "+entry.Model, //nolint:spancheck // ended by endAttempt
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attrOperation.String(operationChat), attrRequestModel.String(entry.Model),
			attrProvider.String(entry.Provider), attrRetry.Int(try),
		))
}

// endAttempt ends an attempt's span, marking a failure with its type: the
// provider's status, a timeout, or _OTHER. Error text stays out of traces.
func endAttempt(span trace.Span, attempt Attempt) {
	defer span.End()
	if attempt.Err == nil {
		return
	}
	errorType := errorTypeOther
	switch {
	case attempt.Status > 0:
		errorType = strconv.Itoa(attempt.Status)
	case errors.Is(attempt.Err, context.DeadlineExceeded):
		errorType = errorTypeTimeout
	}
	span.SetAttributes(attrErrorType.String(errorType))
	span.SetStatus(codes.Error, "provider call failed")
}

// answered adds what the provider answered to the attempt span in ctx.
func answered(ctx context.Context, response chat.Response) {
	trace.SpanFromContext(ctx).SetAttributes(
		attrResponseID.String(response.ID), attrResponseMdl.String(response.Model),
		attrInputTokens.Int(response.Usage.PromptTokens), attrOutputTokens.Int(response.Usage.CompletionTokens),
	)
}

// skipped notes on the request's span that an entry was passed over
// without a call (its breaker is open, or it names no configured provider).
func skipped(ctx context.Context, entry policy.Entry, reason error) {
	trace.SpanFromContext(ctx).AddEvent("provider skipped", trace.WithAttributes(
		attrProvider.String(entry.Provider), attrRequestModel.String(entry.Model),
		attrSkipReason.String(reason.Error()),
	))
}
