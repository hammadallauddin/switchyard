package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/spending"
)

func TestWriteRouteError_Budget(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err        error
		wantStatus int
		wantCode   string
	}{
		"over budget": {
			err: spending.ErrBudgetExceeded, wantStatus: http.StatusTooManyRequests, wantCode: codeBudgetExceeded,
		},
		"budget store down": {
			err: spending.ErrBudgetUnavailable, wantStatus: http.StatusServiceUnavailable, wantCode: codeBudgetUnavailable,
		},
		"wrapped over budget": {
			err: fmt.Errorf("team x: %w", spending.ErrBudgetExceeded), wantStatus: http.StatusTooManyRequests,
			wantCode: codeBudgetExceeded,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			writeRouteError(recorder, tc.err)
			require.Equal(t, tc.wantStatus, recorder.Code)
			var body errorBody
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
			assert.Equal(t, tc.wantCode, body.Error.Code)
		})
	}
}
