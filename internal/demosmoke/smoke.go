// Package demosmoke checks a deployed ColdTrace dashboard from the outside,
// the way a visitor uses it: liveness, security headers, the API's health
// and release version as the overview page shows them, a demo sign-in, the
// live board and its change stream, and whether readings are arriving.
//
// It only reads (plus signing in and out), so it may run against the public
// demo every few minutes. The API is private, so everything goes through the
// dashboard's own pages.
package demosmoke

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Config says what to check.
type Config struct {
	// WebURL is the dashboard origin, e.g. https://demo.coldtrace.example.
	WebURL string
	// Email and Password of a demo account with shipments:read and
	// pipeline:read (the dispatcher by default).
	Email, Password string
	// ExpectVersion, when set, must equal the version the overview reports.
	ExpectVersion string
	// AllowHTTP permits a plain http:// WebURL (local runs only).
	AllowHTTP bool
	// AllowIdleIngest accepts "no live readings" (no simulator running).
	AllowIdleIngest bool
	// Timeout bounds each request; the stream check waits this long for
	// its first bytes.
	Timeout time.Duration
}

// DefaultEmail is the fictional dispatcher of the seeded demo organization.
const DefaultEmail = "dana@nordic-pharma.example"

// Check is one step's outcome.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Report is the outcome of a run.
type Report struct {
	WebURL  string  `json:"webUrl"`
	Version string  `json:"version,omitempty"`
	OK      bool    `json:"ok"`
	Checks  []Check `json:"checks"`
}

// ErrConfig marks a configuration problem (as opposed to a failed check).
var ErrConfig = errors.New("configuration")

// Validate checks cfg and returns the parsed origin.
func (cfg Config) Validate() (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(cfg.WebURL, "/"))
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("%w: web URL must be an origin such as https://demo.example.com", ErrConfig)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && cfg.AllowHTTP:
	default:
		return nil, fmt.Errorf("%w: web URL must use https (plain http only with -allow-http)", ErrConfig)
	}
	if cfg.Email == "" || cfg.Password == "" {
		return nil, fmt.Errorf("%w: email and password of a demo account are required", ErrConfig)
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("%w: timeout must be positive", ErrConfig)
	}
	u.Path = ""
	return u, nil
}

// Run performs every check in order. Later checks that need a session are
// skipped (and failed) when sign-in fails. It returns an error only for a
// configuration problem.
func Run(ctx context.Context, cfg Config, transport http.RoundTripper) (Report, error) {
	origin, err := cfg.Validate()
	if err != nil {
		return Report{}, err
	}
	jar, _ := cookiejar.New(nil)
	r := &runner{
		ctx:    ctx,
		cfg:    cfg,
		origin: origin,
		client: &http.Client{
			Transport: transport,
			Jar:       jar,
			Timeout:   cfg.Timeout,
			// Redirects are part of what is checked (sign-in answers 303).
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		report: Report{WebURL: origin.String()},
	}

	r.check("healthz", r.healthz)
	r.check("security_headers", r.headers)
	r.check("api_health", r.overview)
	if r.check("sign_in", r.signIn) {
		r.check("board", r.board)
		r.check("live_stream", r.stream)
		r.check("ingestion", r.ingestion)
		r.check("sign_out", r.signOut)
	} else {
		for _, name := range []string{"board", "live_stream", "ingestion", "sign_out"} {
			r.report.Checks = append(r.report.Checks, Check{Name: name, Detail: "skipped: not signed in"})
		}
	}

	r.report.OK = true
	for _, c := range r.report.Checks {
		r.report.OK = r.report.OK && c.OK
	}
	return r.report, nil
}

type runner struct {
	ctx    context.Context
	cfg    Config
	origin *url.URL
	client *http.Client
	report Report
}

func (r *runner) check(name string, f func() (string, error)) bool {
	detail, err := f()
	c := Check{Name: name, OK: err == nil, Detail: detail}
	if err != nil {
		c.Detail = err.Error()
	}
	r.report.Checks = append(r.report.Checks, c)
	return c.OK
}

func (r *runner) do(method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(r.ctx, method, r.origin.String()+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	// SvelteKit answers form actions with a redirect only for HTML clients.
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "text/html")
	}
	res, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return res, nil
}

// get fetches a page and returns its headers and body (≤4 MiB) when the
// status is want.
func (r *runner) get(path string, want int) (http.Header, string, error) {
	res, err := r.do(http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, "", fmt.Errorf("GET %s: read body: %w", path, err)
	}
	if res.StatusCode != want {
		return nil, "", fmt.Errorf("GET %s: status %d, want %d", path, res.StatusCode, want)
	}
	return res.Header, string(b), nil
}

func (r *runner) healthz() (string, error) {
	_, body, err := r.get("/healthz", http.StatusOK)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(body) != "ok" {
		return "", errors.New("GET /healthz: body is not ok")
	}
	return "dashboard process is up", nil
}

func (r *runner) headers() (string, error) {
	header, _, err := r.get("/login", http.StatusOK)
	if err != nil {
		return "", err
	}
	var missing []string
	if csp := header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src") {
		missing = append(missing, "content-security-policy")
	}
	if !strings.EqualFold(header.Get("X-Content-Type-Options"), "nosniff") {
		missing = append(missing, "x-content-type-options: nosniff")
	}
	if !strings.EqualFold(header.Get("X-Frame-Options"), "DENY") {
		missing = append(missing, "x-frame-options: DENY")
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("sign-in page lacks %s", strings.Join(missing, ", "))
	}
	return "CSP, nosniff and frame denial on the sign-in page", nil
}

var versionRe = regexp.MustCompile(`Online</strong>[^<]*?version ([0-9A-Za-z.+-]+)`)

func (r *runner) overview() (string, error) {
	_, body, err := r.get("/", http.StatusOK)
	if err != nil {
		return "", err
	}
	m := versionRe.FindStringSubmatch(body)
	if m == nil {
		return "", errors.New("the overview does not show the API as online")
	}
	r.report.Version = m[1]
	if r.cfg.ExpectVersion != "" && m[1] != r.cfg.ExpectVersion {
		return "", fmt.Errorf("API reports version %s, want %s", m[1], r.cfg.ExpectVersion)
	}
	return "API online, version " + m[1], nil
}

func (r *runner) signIn() (string, error) {
	form := url.Values{"email": {r.cfg.Email}, "password": {r.cfg.Password}}
	res, err := r.do(http.MethodPost, "/login", strings.NewReader(form.Encode()), http.Header{
		"Content-Type": {"application/x-www-form-urlencoded"},
		"Origin":       {r.origin.String()},
	})
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		// The password is never part of the message.
		return "", fmt.Errorf("sign-in as %s: status %d, want 303", r.cfg.Email, res.StatusCode)
	}
	for _, c := range r.client.Jar.Cookies(r.origin) {
		if c.Name == "ct_session" || c.Name == "__Host-ct_session" {
			return "signed in as " + r.cfg.Email, nil
		}
	}
	return "", errors.New("sign-in answered 303 but set no session cookie")
}

func (r *runner) board() (string, error) {
	_, body, err := r.get("/board", http.StatusOK)
	if err != nil {
		return "", err
	}
	if !strings.Contains(body, "Fresh means a reading within") {
		return "", errors.New("the board page did not render its freshness policy")
	}
	return fmt.Sprintf("board rendered, %d shipments listed", strings.Count(body, `class="badge fresh-`)), nil
}

func (r *runner) stream() (string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, r.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.origin.String()+"/board/stream", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/event-stream")
	// The stream outlives the client's request timeout; the context ends it.
	client := *r.client
	client.Timeout = 0
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET /board/stream: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return "", fmt.Errorf("GET /board/stream: status %d, content type %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	line, err := bufio.NewReader(res.Body).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("GET /board/stream: no data within %s: %w", r.cfg.Timeout, err)
	}
	if !strings.HasPrefix(line, "retry:") && !strings.HasPrefix(line, ":") && !strings.HasPrefix(line, "id:") && !strings.HasPrefix(line, "event:") {
		return "", errors.New("GET /board/stream: the first line is not server-sent events")
	}
	return "change stream connected", nil
}

// pipelineCheck finds a check's status on the pipeline page.
func pipelineCheck(body, id string) (string, bool) {
	re := regexp.MustCompile(`class="check check-([a-z]+)[^"]*" data-check="` + regexp.QuoteMeta(id) + `"`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// ingestion passes when readings arrive. ingest_lag only counts sensors on
// in-transit shipments; the demo simulator's sensors are not assigned, so
// while it is idle dropped_readings (anything received in the last 24 hours)
// shows whether the stream is alive.
func (r *runner) ingestion() (string, error) {
	_, body, err := r.get("/pipeline", http.StatusOK)
	if err != nil {
		return "", err
	}
	lag, ok1 := pipelineCheck(body, "ingest_lag")
	received, ok2 := pipelineCheck(body, "dropped_readings")
	if !ok1 || !ok2 {
		return "", errors.New("the pipeline page shows no ingestion checks")
	}
	switch {
	case lag == "critical" || received == "critical":
		return "", fmt.Errorf("ingestion is critical (lag %s, received %s)", lag, received)
	case lag == "ok" || lag == "warning":
		return "readings from shipment sensors arriving (lag " + lag + ")", nil
	case received == "ok" || received == "warning":
		return "readings arriving (none from shipment sensors)", nil
	case r.cfg.AllowIdleIngest:
		return "no readings (allowed)", nil
	default:
		return "", errors.New("no readings received: is the demo simulator running?")
	}
}

func (r *runner) signOut() (string, error) {
	res, err := r.do(http.MethodPost, "/logout", strings.NewReader(""), http.Header{
		"Content-Type": {"application/x-www-form-urlencoded"},
		"Origin":       {r.origin.String()},
	})
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/login" {
		return "", fmt.Errorf("sign-out: status %d, want 303 to /login", res.StatusCode)
	}
	return "signed out (API session revoked)", nil
}
