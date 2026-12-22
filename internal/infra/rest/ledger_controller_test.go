package rest

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/admin"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

var errLedgerDown = errors.New("ledger down")

// fakeLedger answers with err, or fixed totals, recording what was asked.
type fakeLedger struct {
	err    error
	month  time.Time
	period usage.Period
	group  usage.GroupBy
}

func (f *fakeLedger) MonthToDate(_ context.Context, _ string, month time.Time) (budget.Micros, error) {
	f.month = month
	return 1250, f.err
}

func (f *fakeLedger) Report(_ context.Context, period usage.Period, group usage.GroupBy) ([]usage.Total, error) {
	f.period, f.group = period, group
	return []usage.Total{{Group: "flash", PromptTokens: 12, CompletionTokens: 3, Cost: 40, Requests: 2}}, f.err
}

func (f *fakeLedger) KeysLastUsed(context.Context) ([]usage.KeyActivity, error) {
	return []usage.KeyActivity{{KeyID: keyID, TeamID: teamID, LastUsedAt: adminNow}}, f.err
}

func newLedgerHandler(t *testing.T, ledger ledgerReader, teams teamFinder, logs *bytes.Buffer) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	auth, err := NewAdminAuth(platform.Secret(testAdminToken), 0, &fakeAuditor{}, time.Now, logger)
	require.NoError(t, err)
	now := func() time.Time { return adminNow }
	return NewHandler(logger, Controllers{
		Health: NewHealthController(platform.NewHealth(nil)),
		Docs:   NewDocsController(),
		Admin:  NewAdminController(&fakeAdmin{}, auth, now, logger),
		Ledger: NewLedgerController(ledger, teams, now, logger),
	})
}

func TestAPI_MonthToDate(t *testing.T) {
	t.Parallel()
	ledger := &fakeLedger{}
	handler := newLedgerHandler(t, ledger, &fakeAdmin{}, &bytes.Buffer{})

	recorder := adminCall(t, handler, http.MethodGet, "/admin/v1/spend/month-to-date?team="+teamID+"&month=2026-11", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `{"team_id":"`+teamID+`","month":"2026-11","cost_micros":1250}`, recorder.Body.String())
	assert.Equal(t, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), ledger.month)

	recorder = adminCall(t, handler, http.MethodGet, "/admin/v1/spend/month-to-date?team="+teamID, "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), `"month":"2026-12"`, "this month when left out")
}

func TestAPI_MonthToDateErrors(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		query  string
		ledger *fakeLedger
		teams  *fakeAdmin
		want   int
	}{
		"no team":      {query: "", want: http.StatusBadRequest},
		"bad team":     {query: "team=support", want: http.StatusBadRequest},
		"bad month":    {query: "team=" + teamID + "&month=2026-13", want: http.StatusBadRequest},
		"unknown team": {query: "team=" + teamID, teams: &fakeAdmin{err: admin.ErrTeamNotFound}, want: http.StatusNotFound},
		"ledger down": {
			query: "team=" + teamID, ledger: &fakeLedger{err: errLedgerDown}, want: http.StatusInternalServerError,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ledger, teams := tc.ledger, tc.teams
			if ledger == nil {
				ledger = &fakeLedger{}
			}
			if teams == nil {
				teams = &fakeAdmin{}
			}
			var logs bytes.Buffer
			handler := newLedgerHandler(t, ledger, teams, &logs)
			recorder := adminCall(t, handler, http.MethodGet, "/admin/v1/spend/month-to-date?"+tc.query, "")
			assert.Equal(t, tc.want, recorder.Code, recorder.Body.String())
			if tc.want == http.StatusInternalServerError {
				assert.NotContains(t, recorder.Body.String(), "ledger down", "the cause is logged, not returned")
				assert.Contains(t, logs.String(), "ledger down")
			}
		})
	}
}

func TestAPI_SpendReport(t *testing.T) {
	t.Parallel()
	ledger := &fakeLedger{}
	handler := newLedgerHandler(t, ledger, &fakeAdmin{}, &bytes.Buffer{})

	recorder := adminCall(t, handler, http.MethodGet,
		"/admin/v1/reports/spend?from=2026-12-01&to=2026-12-31&group_by=model", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `{"from":"2026-12-01","to":"2026-12-31","group_by":"model","data":[
		{"group":"flash","prompt_tokens":12,"completion_tokens":3,"cost_micros":40,"requests":2}]}`,
		recorder.Body.String())
	assert.Equal(t, usage.ByModel, ledger.group)
	assert.Equal(t, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), ledger.period.To)
}

func TestAPI_ReportBadGroupBy400(t *testing.T) {
	t.Parallel()
	handler := newLedgerHandler(t, &fakeLedger{}, &fakeAdmin{}, &bytes.Buffer{})
	for _, group := range []string{"", "key"} {
		recorder := adminCall(t, handler, http.MethodGet,
			"/admin/v1/reports/spend?from=2026-12-01&to=2026-12-31&group_by="+group, "")
		assert.Equal(t, http.StatusBadRequest, recorder.Code, group)
		assert.Contains(t, recorder.Body.String(), "group_by must be team, model or day")
	}
}

func TestAPI_ReportDateRangeValidation(t *testing.T) {
	t.Parallel()
	handler := newLedgerHandler(t, &fakeLedger{}, &fakeAdmin{}, &bytes.Buffer{})
	tests := map[string]string{
		"no dates":       "group_by=team",
		"bad from":       "from=2026-12&to=2026-12-31&group_by=team",
		"to before from": "from=2026-12-31&to=2026-12-01&group_by=team",
		"over a year":    "from=2025-01-01&to=2026-12-31&group_by=team",
	}
	for name, query := range tests {
		recorder := adminCall(t, handler, http.MethodGet, "/admin/v1/reports/spend?"+query, "")
		assert.Equal(t, http.StatusBadRequest, recorder.Code, name)
		assert.Contains(t, recorder.Body.String(), `"code":"invalid_request"`, name)
	}
	recorder := adminCall(t, newLedgerHandler(t, &fakeLedger{err: errLedgerDown}, &fakeAdmin{}, &bytes.Buffer{}),
		http.MethodGet, "/admin/v1/reports/spend?from=2026-12-01&to=2026-12-01&group_by=day", "")
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
}

func TestAPI_KeysLastUsed(t *testing.T) {
	t.Parallel()
	handler := newLedgerHandler(t, &fakeLedger{}, &fakeAdmin{}, &bytes.Buffer{})
	recorder := adminCall(t, handler, http.MethodGet, "/admin/v1/keys/last-used", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, `{"data":[{"key_id":"`+keyID+`","team_id":"`+teamID+`","last_used_at":"2026-12-22T09:00:00Z"}]}`,
		recorder.Body.String())

	failing := newLedgerHandler(t, &fakeLedger{err: errLedgerDown}, &fakeAdmin{}, &bytes.Buffer{})
	assert.Equal(t, http.StatusInternalServerError,
		adminCall(t, failing, http.MethodGet, "/admin/v1/keys/last-used", "").Code)
}

func TestAPI_ReportsNeedTheAdminToken(t *testing.T) {
	t.Parallel()
	handler := newLedgerHandler(t, &fakeLedger{}, &fakeAdmin{}, &bytes.Buffer{})
	for _, path := range []string{
		"/admin/v1/spend/month-to-date?team=" + teamID,
		"/admin/v1/reports/spend?from=2026-12-01&to=2026-12-31&group_by=team",
		"/admin/v1/keys/last-used",
	} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		assert.Equal(t, http.StatusUnauthorized, recorder.Code, path)
	}
}
