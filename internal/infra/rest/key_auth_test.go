package rest

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/hammadallauddin/switchyard/internal/app/access"
	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
)

const testTeamKey = "sk-sy-team-key-for-tests"

// fixedKeys serves one snapshot (nil: not loaded yet).
type fixedKeys struct{ snapshot *access.Snapshot }

func (f fixedKeys) Current() *access.Snapshot { return f.snapshot }

func testKeys() fixedKeys {
	return fixedKeys{snapshot: access.NewSnapshot([]access.Credential{{
		KeyID: "key-1", KeyHash: tenancy.HashKey(testTeamKey),
		Team: access.Team{ID: "team-1", Slug: "support-assist", Limits: tenancy.Limits{RPS: 20, Burst: 40}},
	}})}
}

// teamEcho answers 200 with the caller's key and team slug.
func teamEcho(w http.ResponseWriter, r *http.Request) {
	caller, ok := CallerFrom(r.Context())
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write([]byte(caller.KeyID + " " + caller.Team.Slug))
}

func TestKeyAuth_Guard(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		keys          fixedKeys
		authorization string
		wantStatus    int
		wantCode      string
	}{
		"valid key":   {keys: testKeys(), authorization: "Bearer " + testTeamKey, wantStatus: http.StatusOK},
		"missing key": {keys: testKeys(), wantStatus: http.StatusUnauthorized, wantCode: codeInvalidAPIKey},
		"unknown key": {
			keys: testKeys(), authorization: "Bearer sk-sy-x", wantStatus: http.StatusUnauthorized, wantCode: codeInvalidAPIKey,
		},
		"no bearer prefix": {
			keys: testKeys(), authorization: testTeamKey, wantStatus: http.StatusUnauthorized, wantCode: codeInvalidAPIKey,
		},
		"not loaded yet": {
			authorization: "Bearer " + testTeamKey, wantStatus: http.StatusServiceUnavailable, wantCode: codeNotReady,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
			if tc.authorization != "" {
				request.Header.Set("Authorization", tc.authorization)
			}
			NewKeyAuth(tc.keys, time.Now).guard(teamEcho)(recorder, request)

			require.Equal(t, tc.wantStatus, recorder.Code, recorder.Body.String())
			if tc.wantCode == "" {
				assert.Equal(t, "key-1 support-assist", recorder.Body.String())
				return
			}
			var body errorBody
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
			assert.Equal(t, tc.wantCode, body.Error.Code)
			if tc.wantStatus == http.StatusServiceUnavailable {
				assert.Equal(t, notReadyRetryAfter, recorder.Header().Get("Retry-After"))
			}
		})
	}
}

func TestCallerFrom_NoCallerWithoutTheGuard(t *testing.T) {
	t.Parallel()
	_, ok := CallerFrom(t.Context())
	assert.False(t, ok)
}

func TestNewHandler_ChatNeedsAKeyWhenKeysAreOn(t *testing.T) {
	t.Parallel()
	// Only the guard is real: it must answer before the (nil) chat controller runs.
	handler := NewHandler(slog.New(slog.DiscardHandler), Controllers{Keys: NewKeyAuth(testKeys(), time.Now)})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil))
	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
}

func TestKeyAuth_NamesTheTeamOnTheRequestSpan(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	ctx, span := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test").Start(t.Context(), "request")
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	request.Header.Set("Authorization", "Bearer "+testTeamKey)
	NewKeyAuth(testKeys(), time.Now).guard(teamEcho)(httptest.NewRecorder(), request)
	span.End()

	require.Len(t, spans.Ended(), 1)
	assert.Contains(t, spans.Ended()[0].Attributes(), attribute.String("switchyard.team", "support-assist"))
}
