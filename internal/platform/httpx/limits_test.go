package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRateLimiterWindows(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	l := NewRateLimiter(2, time.Minute, func() time.Time { return now })
	for i := range 2 {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("request %d refused", i+1)
		}
	}
	now = now.Add(20 * time.Second)
	ok, wait := l.Allow("a")
	if ok || wait != 40*time.Second {
		t.Fatalf("third request: %v %v", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("other key shares the budget")
	}
	now = now.Add(40 * time.Second)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("new window still refused")
	}
}

func TestRateLimiterOff(t *testing.T) {
	for _, l := range []*RateLimiter{nil, NewRateLimiter(0, time.Minute, nil), NewRateLimiter(-1, time.Minute, nil)} {
		for range 1000 {
			if ok, _ := l.Allow("a"); !ok {
				t.Fatal("disabled limiter refused")
			}
		}
	}
}

func TestRateLimiterSweepsExpiredKeys(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewRateLimiter(1, time.Second, func() time.Time { return now })
	for i := range maxRateKeys {
		l.Allow(strconv.Itoa(i))
	}
	now = now.Add(2 * time.Second)
	l.Allow("fresh")
	if n := len(l.entries); n != 1 {
		t.Fatalf("%d keys after sweep", n)
	}
}

func TestWriteRateLimitedRoundsUp(t *testing.T) {
	for wait, want := range map[time.Duration]string{0: "1", 300 * time.Millisecond: "1", 1500 * time.Millisecond: "2", time.Minute: "60"} {
		rr := httptest.NewRecorder()
		WriteRateLimited(rr, httptest.NewRequest(http.MethodGet, "/", nil), wait)
		if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != want ||
			!strings.Contains(rr.Body.String(), `"rate_limited"`) {
			t.Fatalf("%v: %d %q %s", wait, rr.Code, rr.Header().Get("Retry-After"), rr.Body)
		}
	}
}

func TestLimitBody(t *testing.T) {
	var read int
	h := LimitBody(10)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		read = len(b)
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	}))

	// Declared too large: refused before the handler runs.
	read = -1
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", 11))))
	if rr.Code != http.StatusRequestEntityTooLarge || read != -1 || !strings.Contains(rr.Body.String(), "body_too_large") {
		t.Fatalf("declared: %d read %d %s", rr.Code, read, rr.Body)
	}

	// Unknown length (chunked): the reader stops at the limit.
	req := httptest.NewRequest(http.MethodPost, "/", io.MultiReader(strings.NewReader(strings.Repeat("x", 50))))
	req.ContentLength = -1
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge || read > 10 {
		t.Fatalf("chunked: %d read %d", rr.Code, read)
	}

	// Within the limit.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("small")))
	if rr.Code != http.StatusOK || read != 5 {
		t.Fatalf("small: %d read %d", rr.Code, read)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	h := SecurityHeaders(APISecurityHeaders)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, r, http.StatusNotFound, "not_found", "nope")
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	for k, v := range APISecurityHeaders {
		if got := rr.Header().Get(k); got != v {
			t.Fatalf("%s = %q", k, got)
		}
	}
	if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("csp %q", csp)
	}
}
