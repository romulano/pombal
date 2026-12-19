package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"pombal/internal/core"
)

type BreakerState string

const (
	StateUp       BreakerState = "up"
	StateDegraded BreakerState = "degraded"
	StateDown     BreakerState = "down"
)

// breaker is a minimal circuit breaker: after `threshold` consecutive provider
// failures it opens for `cooldown`, during which auto-selection skips it.
type breaker struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	failures  int
	openUntil time.Time
	lastErr   string
	lastErrAt time.Time
	lastOKAt  time.Time
}

func newBreaker(threshold int, cooldown time.Duration) *breaker {
	return &breaker{threshold: threshold, cooldown: cooldown}
}

func (b *breaker) allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return time.Now().After(b.openUntil)
}

func (b *breaker) record(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !countsAsFailure(err) {
		if err == nil {
			b.failures = 0
			b.lastOKAt = time.Now()
		}
		return
	}
	b.failures++
	b.lastErr, b.lastErrAt = err.Error(), time.Now()
	if b.failures >= b.threshold {
		b.openUntil = time.Now().Add(b.cooldown)
	}
}

func (b *breaker) snapshot() (state BreakerState, lastErr string, lastErrAt, lastOKAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case time.Now().Before(b.openUntil):
		state = StateDown
	case b.failures > 0:
		state = StateDegraded
	default:
		state = StateUp
	}
	return state, b.lastErr, b.lastErrAt, b.lastOKAt
}

func countsAsFailure(err error) bool {
	switch {
	case err == nil,
		errors.Is(err, context.Canceled),
		errors.Is(err, core.ErrNotFound),
		errors.Is(err, core.ErrInvalidInput),
		errors.Is(err, core.ErrNotSupported),
		errors.Is(err, core.ErrInboxExpired):
		return false
	}
	return true
}
