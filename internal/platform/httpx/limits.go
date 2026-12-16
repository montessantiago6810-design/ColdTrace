package httpx

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// APISecurityHeaders are set on every API response. The API only serves
// JSON, CSV and snapshot downloads, so nothing it returns may run scripts,
// load resources or be framed.
var APISecurityHeaders = map[string]string{
	"Content-Security-Policy":      "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'",
	"X-Content-Type-Options":       "nosniff",
	"X-Frame-Options":              "DENY",
	"Referrer-Policy":              "no-referrer",
	"Cross-Origin-Resource-Policy": "same-origin",
}

// SecurityHeaders sets headers on every response before the handler runs,
// so error responses written by any middleware carry them too.
func SecurityHeaders(headers map[string]string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			for k, v := range headers {
				h.Set(k, v)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MaxRequestBody is the outer bound on any request body the API reads.
// Endpoints set tighter limits of their own (DecodeJSON, backfill); this
// one protects handlers that might read a body without a limit.
const MaxRequestBody = 1 << 20

// LimitBody refuses bodies declared larger than limit with 413 before the
// handler runs and caps the body reader at limit for the rest (chunked
// bodies of unknown length).
func LimitBody(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > limit {
				WriteError(w, r, http.StatusRequestEntityTooLarge, "body_too_large", "request body is too large")
				return
			}
			if r.Body != nil && r.Body != http.NoBody {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimiter counts requests per key in fixed windows. It is in memory,
// so each API replica counts on its own (staging runs one replica).
type RateLimiter struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]*rateEntry
}

type rateEntry struct {
	count int
	start time.Time
}

// maxRateKeys bounds the memory of a limiter; expired windows are swept
// when it is reached.
const maxRateKeys = 100_000

// NewRateLimiter allows limit requests per key within window. A limit of
// zero or less disables the limiter (Allow always succeeds).
func NewRateLimiter(limit int, window time.Duration, now func() time.Time) *RateLimiter {
	if now == nil {
		now = time.Now
	}
	return &RateLimiter{limit: limit, window: window, now: now, entries: map[string]*rateEntry{}}
}

// Allow counts one request for key. When the window's budget is used up
// it returns false and how long until the window ends.
func (l *RateLimiter) Allow(key string) (bool, time.Duration) {
	if l == nil || l.limit <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e, ok := l.entries[key]
	if !ok || now.Sub(e.start) >= l.window {
		if !ok && len(l.entries) >= maxRateKeys {
			l.sweep(now)
		}
		l.entries[key] = &rateEntry{count: 1, start: now}
		return true, 0
	}
	if e.count >= l.limit {
		return false, l.window - now.Sub(e.start)
	}
	e.count++
	return true, 0
}

func (l *RateLimiter) sweep(now time.Time) {
	for k, e := range l.entries {
		if now.Sub(e.start) >= l.window {
			delete(l.entries, k)
		}
	}
}

// WriteRateLimited writes 429 with a Retry-After of whole seconds
// (rounded up, at least 1).
func WriteRateLimited(w http.ResponseWriter, r *http.Request, retryAfter time.Duration) {
	secs := int(math.Ceil(retryAfter.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	WriteError(w, r, http.StatusTooManyRequests, "rate_limited", "too many requests, try again later")
}
