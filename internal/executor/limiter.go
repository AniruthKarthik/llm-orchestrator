package executor

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

// Limiter defines the interface for rate limiting.
type Limiter interface {
	Wait(ctx context.Context) error
	Allow() bool
}

// TokenBucketLimiter implements the token bucket algorithm.
type TokenBucketLimiter struct {
	rate       float64 // tokens per second
	capacity   float64
	tokens     float64
	lastRefill time.Time
	mu         sync.Mutex
	invalid    bool
}

func NewTokenBucketLimiter(rate, capacity float64) *TokenBucketLimiter {
	return &TokenBucketLimiter{
		invalid:    rate <= 0 || capacity < 1 || math.IsNaN(rate) || math.IsInf(rate, 0) || math.IsNaN(capacity) || math.IsInf(capacity, 0),
		rate:       rate,
		capacity:   capacity,
		tokens:     capacity,
		lastRefill: time.Now(),
	}
}

func (l *TokenBucketLimiter) refill() {
	now := time.Now()
	elapsed := now.Sub(l.lastRefill).Seconds()
	l.tokens += elapsed * l.rate
	if l.tokens > l.capacity {
		l.tokens = l.capacity
	}
	l.lastRefill = now
}

func (l *TokenBucketLimiter) Wait(ctx context.Context) error {
	if l.invalid {
		return errors.New("token bucket requires a finite positive rate and capacity of at least one")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		l.refill()
		if l.tokens >= 1 {
			l.tokens -= 1
			l.mu.Unlock()
			return nil
		}

		// Calculate sleep time
		needed := 1 - l.tokens
		sleepTime := time.Duration(max(1, min(needed/l.rate, (24*time.Hour).Seconds())*float64(time.Second)))
		l.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sleepTime):
			// Try again
		}
	}
}

func (l *TokenBucketLimiter) Allow() bool {
	if l.invalid {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refill()
	if l.tokens >= 1 {
		l.tokens -= 1
		return true
	}
	return false
}

// ConcurrencyLimiter limits the number of concurrent executions using a semaphore.
type ConcurrencyLimiter struct {
	sem chan struct{}
}

func NewConcurrencyLimiter(limit int) *ConcurrencyLimiter {
	return &ConcurrencyLimiter{
		sem: make(chan struct{}, max(1, limit)),
	}
}

func (l *ConcurrencyLimiter) Acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case l.sem <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.Release()
			return err
		}
		return nil
	}
}

func (l *ConcurrencyLimiter) Release() {
	<-l.sem
}

type taskAttemptPermitKey struct{}

// The active attempt and its synchronous tool loop own this permit.
type taskAttemptPermit struct {
	limiter *ConcurrencyLimiter
	task    *core.Task
	held    bool
}

func (p *taskAttemptPermit) acquire(ctx context.Context) error {
	if err := p.limiter.Acquire(ctx); err != nil {
		return err
	}
	p.held = true
	return nil
}

func (p *taskAttemptPermit) release() {
	if p.held {
		p.limiter.Release()
		p.held = false
	}
}
