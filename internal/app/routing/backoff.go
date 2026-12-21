package routing

import "time"

// Backoff returns how long to wait before retry number attempt (0 for the
// first retry): a random point in [0, min(maxDelay, base*2^attempt)), the
// "full jitter" strategy, so clients that failed together don't retry
// together. rnd returns a number in [0, 1), such as rand.Float64.
func Backoff(attempt int, base, maxDelay time.Duration, rnd func() float64) time.Duration {
	ceiling := min(base, maxDelay)
	for range attempt {
		if ceiling >= maxDelay/2 { // doubling would pass maxDelay (and never overflows)
			ceiling = maxDelay
			break
		}
		ceiling *= 2
	}
	return time.Duration(rnd() * float64(ceiling))
}
