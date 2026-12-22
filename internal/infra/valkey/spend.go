package valkey

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

// spendExpiry keeps a month's counter a little past the month, then lets it go.
const spendExpiry = 40 * 24 * time.Hour

var (
	//go:embed reserve.lua
	reserveSource string
	//go:embed add.lua
	addSource string

	reserveScript = redis.NewScript(reserveSource) //nolint:gochecknoglobals // a compiled constant
	addScript     = redis.NewScript(addSource)     //nolint:gochecknoglobals // a compiled constant
)

// outcomes maps the reserve script's answer to the tracker's.
//
//nolint:gochecknoglobals // a constant table
var outcomes = [...]spending.ReserveOutcome{spending.Reserved, spending.Denied, spending.Missing}

var _ spending.Counter = (*SpendCounter)(nil)

// SpendCounter keeps each team's monthly spend in Valkey.
type SpendCounter struct {
	client redis.Cmdable
}

// NewSpendCounter returns a counter on client.
func NewSpendCounter(client redis.Cmdable) *SpendCounter {
	return &SpendCounter{client: client}
}

// Reserve adds amount to key if the total stays within limit.
func (c *SpendCounter) Reserve(
	ctx context.Context, key string, amount, limit budget.Micros,
) (spending.ReserveOutcome, budget.Micros, error) {
	reply, err := reserveScript.Run(ctx, c.client, []string{key},
		int64(amount), int64(limit), int64(spendExpiry.Seconds())).Int64Slice()
	if err != nil {
		return 0, 0, fmt.Errorf("reserve spend on %s: %w", key, err)
	}
	if len(reply) != 2 || reply[0] < 0 || int(reply[0]) >= len(outcomes) {
		return 0, 0, fmt.Errorf("reserve spend on %s: %w", key, errBadReply)
	}
	return outcomes[reply[0]], budget.Micros(reply[1]), nil
}

// Seed creates key at total unless another replica already has.
func (c *SpendCounter) Seed(ctx context.Context, key string, total budget.Micros) error {
	if err := c.client.SetNX(ctx, key, int64(total), spendExpiry).Err(); err != nil {
		return fmt.Errorf("seed spend on %s: %w", key, err)
	}
	return nil
}

// Add changes an existing key by delta.
func (c *SpendCounter) Add(ctx context.Context, key string, delta budget.Micros) error {
	if err := addScript.Run(ctx, c.client, []string{key}, int64(delta)).Err(); err != nil {
		return fmt.Errorf("settle spend on %s: %w", key, err)
	}
	return nil
}
