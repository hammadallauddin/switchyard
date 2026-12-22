package usage

import (
	"errors"
	"fmt"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

const (
	// MaxReportDays is the longest period one report covers.
	MaxReportDays = 366
	hoursPerDay   = 24
)

// Problems with a report's request.
var (
	ErrInvalidGroupBy = errors.New("group_by must be team, model or day")
	ErrInvalidPeriod  = errors.New("invalid period")
)

// GroupBy is what a spend report totals by.
type GroupBy string

// The groupings a report supports.
const (
	ByTeam  GroupBy = "team"
	ByModel GroupBy = "model"
	ByDay   GroupBy = "day"
)

// ParseGroupBy returns the grouping named s, or ErrInvalidGroupBy.
func ParseGroupBy(s string) (GroupBy, error) {
	switch group := GroupBy(s); group {
	case ByTeam, ByModel, ByDay:
		return group, nil
	default:
		return "", ErrInvalidGroupBy
	}
}

// Period is a range of whole UTC days, both ends included.
type Period struct {
	From, To time.Time // midnight UTC
}

// NewPeriod returns the days between from and to, both included. to must
// not be before from, and the period may span at most MaxReportDays.
func NewPeriod(from, to time.Time) (Period, error) {
	period := Period{From: DayOf(from), To: DayOf(to)}
	if period.To.Before(period.From) {
		return Period{}, fmt.Errorf("%w: to is before from", ErrInvalidPeriod)
	}
	if days := int(period.To.Sub(period.From).Hours()/hoursPerDay) + 1; days > MaxReportDays {
		return Period{}, fmt.Errorf("%w: %d days, more than %d", ErrInvalidPeriod, days, MaxReportDays)
	}
	return period, nil
}

// MonthOf returns the calendar month (UTC) that t falls in.
func MonthOf(t time.Time) Period {
	t = t.UTC()
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	return Period{From: first, To: first.AddDate(0, 1, -1)}
}

// Total is what one group spent over a report's period.
type Total struct {
	Group            string // the team ID, model or day (YYYY-MM-DD)
	PromptTokens     int64
	CompletionTokens int64
	Cost             budget.Micros
	Requests         int64
}

// KeyActivity is when a key last made a call.
type KeyActivity struct {
	KeyID      string
	TeamID     string
	LastUsedAt time.Time
}

// DayOf returns midnight UTC of t's UTC day.
func DayOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
