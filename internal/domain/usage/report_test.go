package usage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGroupBy(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"team", "model", "day"} {
		group, err := ParseGroupBy(name)
		require.NoError(t, err)
		assert.Equal(t, GroupBy(name), group)
	}
	for _, name := range []string{"", "key", "TEAM"} {
		_, err := ParseGroupBy(name)
		require.ErrorIs(t, err, ErrInvalidGroupBy, name)
	}
}

func TestNewPeriod_WholeUTCDays(t *testing.T) {
	t.Parallel()
	karachi := time.FixedZone("PKT", 5*60*60)
	// 02:00 in Karachi on the 2nd is still the 1st in UTC.
	period, err := NewPeriod(time.Date(2026, 12, 2, 2, 0, 0, 0, karachi), time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), period.From)
	assert.Equal(t, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), period.To)
}

func TestNewPeriod_Invalid(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err := NewPeriod(start, start.AddDate(0, 0, -1))
	require.ErrorIs(t, err, ErrInvalidPeriod)
	require.ErrorContains(t, err, "before")

	_, err = NewPeriod(start, start.AddDate(0, 0, MaxReportDays-1))
	require.NoError(t, err, "a full year is allowed")
	_, err = NewPeriod(start, start.AddDate(0, 0, MaxReportDays))
	require.ErrorIs(t, err, ErrInvalidPeriod)
}

func TestMonthOf(t *testing.T) {
	t.Parallel()
	month := MonthOf(time.Date(2028, 2, 14, 12, 0, 0, 0, time.UTC))
	assert.Equal(t, time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC), month.From)
	assert.Equal(t, time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), month.To, "a leap year")
}
