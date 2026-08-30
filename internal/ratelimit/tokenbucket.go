// Package ratelimit implements a classic token bucket used to protect the
// server from packet floods (e.g. a hacked client sending 500 packets/sec).
package ratelimit

import (
	"sync"
	"time"
)

// Bucket is a token bucket. Tokens refill at refillPerSec up to capacity.
// A client that consumes faster than the refill rate drains the bucket and
// gets rejected, at which point the server kicks the connection.
type Bucket struct {
	mu          sync.Mutex
	tokens      float64
	capacity    float64
	refillPerSec float64
	last        time.Time
}

// New creates a bucket full of tokens.
func New(capacity, refillPerSec float64) *Bucket {
	if capacity <= 0 {
		capacity = 1
	}
	if refillPerSec <= 0 {
		refillPerSec = 1
	}
	return &Bucket{
		tokens:       capacity,
		capacity:     capacity,
		refillPerSec: refillPerSec,
		last:         time.Now(),
	}
}

// Take consumes n tokens and reports whether the request is allowed.
func (b *Bucket) Take(n float64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * b.refillPerSec
		if b.tokens > b.capacity {
			b.tokens = b.capacity
		}
		b.last = now
	}
	if b.tokens >= n {
		b.tokens -= n
		return true
	}
	return false
}

// Peek returns the current number of tokens without consuming.
func (b *Bucket) Peek() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(b.last).Seconds()
	t := b.tokens + elapsed*b.refillPerSec
	if t > b.capacity {
		t = b.capacity
	}
	return t
}
