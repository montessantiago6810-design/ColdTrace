package auth

import (
	"sync"
	"time"
)

// LoginLimiter counts failed sign-ins per key (normalized email) in a fixed
// window and blocks further attempts once the limit is reached. It is in
// memory, so each API replica counts on its own.
type LoginLimiter struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]*limiterEntry
}

type limiterEntry struct {
	failures int
	start    time.Time
}

// NewLoginLimiter allows limit failures per key within window.
func NewLoginLimiter(limit int, window time.Duration, now func() time.Time) *LoginLimiter {
	if now == nil {
		now = time.Now
	}
	return &LoginLimiter{limit: limit, window: window, now: now, entries: map[string]*limiterEntry{}}
}

// Allowed reports whether key may try again, and if not, for how long it
// must wait.
func (l *LoginLimiter) Allowed(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		return true, 0
	}
	elapsed := l.now().Sub(e.start)
	if elapsed >= l.window {
		delete(l.entries, key)
		return true, 0
	}
	if e.failures >= l.limit {
		return false, l.window - elapsed
	}
	return true, 0
}

// Failed records a failed attempt.
func (l *LoginLimiter) Failed(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e, ok := l.entries[key]
	if !ok || now.Sub(e.start) >= l.window {
		if len(l.entries) > 100_000 {
			l.sweep(now)
		}
		l.entries[key] = &limiterEntry{failures: 1, start: now}
		return
	}
	e.failures++
}

// Succeeded clears the key's failures.
func (l *LoginLimiter) Succeeded(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *LoginLimiter) sweep(now time.Time) {
	for k, e := range l.entries {
		if now.Sub(e.start) >= l.window {
			delete(l.entries, k)
		}
	}
}
