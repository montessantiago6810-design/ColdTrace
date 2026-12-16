package demosmoke

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const password = "demo-password-123"

// dashboard imitates the SvelteKit dashboard's pages closely enough for the
// checks: the same headers, markup fragments and redirects.
type dashboard struct {
	version   string
	ingest    string
	received  string // dropped_readings status; default idle
	noCSP     bool
	failLogin bool
	silent    bool // stream sends nothing
	signedOut atomic.Bool
}

func (d *dashboard) handler() http.Handler {
	signedIn := func(r *http.Request) bool {
		c, err := r.Cookie("ct_session")
		return err == nil && c.Value == "token" && !d.signedOut.Load()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok\n") })
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) {
		if !d.noCSP {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		fmt.Fprint(w, "<form method=post>…</form>")
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<p class="status-ok svelte-x1"><strong class="svelte-x1">Online</strong> — coldtrace-api, version %s</p>`, d.version)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") == "" || !strings.Contains(r.Header.Get("Accept"), "text/html") {
			http.Error(w, "cross-site form", http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		if d.failLogin || r.PostForm.Get("password") != password || r.PostForm.Get("email") != DefaultEmail {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "ct_session", Value: "token", Path: "/", HttpOnly: true})
		http.Redirect(w, r, "/board", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /board", func(w http.ResponseWriter, r *http.Request) {
		if !signedIn(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		fmt.Fprint(w, `<p>Fresh means a reading within 3 minutes</p><span class="badge fresh-fresh svelte-x1">Live</span>`)
	})
	mux.HandleFunc("GET /board/stream", func(w http.ResponseWriter, r *http.Request) {
		if !signedIn(r) {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		if !d.silent {
			fmt.Fprint(w, "retry: 3000\n\n")
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /pipeline", func(w http.ResponseWriter, r *http.Request) {
		if !signedIn(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		received := d.received
		if received == "" {
			received = "idle"
		}
		fmt.Fprintf(w, `<li class="check check-ok svelte-x1" data-check="evaluator"></li><li class="check check-%s svelte-x1" data-check="ingest_lag"></li><li class="check check-%s svelte-x1" data-check="dropped_readings"></li>`, d.ingest, received)
	})
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		d.signedOut.Store(true)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	return mux
}

func runAgainst(t *testing.T, d *dashboard, mutate func(*Config)) Report {
	t.Helper()
	srv := httptest.NewServer(d.handler())
	t.Cleanup(srv.Close)
	cfg := Config{WebURL: srv.URL, Email: DefaultEmail, Password: password, AllowHTTP: true, Timeout: 2 * time.Second}
	if mutate != nil {
		mutate(&cfg)
	}
	r, err := Run(context.Background(), cfg, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func failed(r Report) []string {
	var out []string
	for _, c := range r.Checks {
		if !c.OK {
			out = append(out, c.Name)
		}
	}
	return out
}

func TestHealthyDemoPassesEveryCheck(t *testing.T) {
	d := &dashboard{version: "1.0.0-rc.1", ingest: "ok"}
	r := runAgainst(t, d, func(c *Config) { c.ExpectVersion = "1.0.0-rc.1" })
	if !r.OK || len(r.Checks) != 8 {
		t.Fatalf("report = %+v", r)
	}
	if r.Version != "1.0.0-rc.1" {
		t.Errorf("version = %q", r.Version)
	}
	if !d.signedOut.Load() {
		t.Error("the run must sign out again")
	}
	for _, c := range r.Checks {
		if strings.Contains(c.Detail, password) {
			t.Errorf("%s detail shows the password", c.Name)
		}
	}
}

func TestEachProblemFailsItsOwnCheck(t *testing.T) {
	cases := []struct {
		name   string
		d      *dashboard
		mutate func(*Config)
		want   []string
	}{
		{"missing CSP", &dashboard{version: "1.0.0", ingest: "ok", noCSP: true}, nil, []string{"security_headers"}},
		{"other version", &dashboard{version: "0.9.0", ingest: "ok"}, func(c *Config) { c.ExpectVersion = "1.0.0" }, []string{"api_health"}},
		{"API down", &dashboard{version: "", ingest: "ok"}, nil, []string{"api_health"}},
		{"simulator stopped", &dashboard{version: "1.0.0", ingest: "idle"}, nil, []string{"ingestion"}},
		{"ingestion critical", &dashboard{version: "1.0.0", ingest: "critical"}, func(c *Config) { c.AllowIdleIngest = true }, []string{"ingestion"}},
		{"dropping everything", &dashboard{version: "1.0.0", ingest: "idle", received: "critical"}, func(c *Config) { c.AllowIdleIngest = true }, []string{"ingestion"}},
		{"silent stream", &dashboard{version: "1.0.0", ingest: "ok", silent: true}, func(c *Config) { c.Timeout = 300 * time.Millisecond }, []string{"live_stream"}},
		{"wrong password", &dashboard{version: "1.0.0", ingest: "ok"}, func(c *Config) { c.Password = "not-the-password" }, []string{"sign_in", "board", "live_stream", "ingestion", "sign_out"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := runAgainst(t, tc.d, tc.mutate)
			if r.OK {
				t.Fatal("report must fail")
			}
			if got := failed(r); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("failed checks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnassignedSensorsCountAsLive(t *testing.T) {
	// The demo simulator's sensors are on no shipment: no lag figures, but
	// readings received.
	for _, received := range []string{"ok", "warning"} {
		r := runAgainst(t, &dashboard{version: "1.0.0", ingest: "idle", received: received}, nil)
		if !r.OK {
			t.Errorf("received %s: failed %v", received, failed(r))
		}
	}
}

func TestIdleIngestionCanBeAllowed(t *testing.T) {
	r := runAgainst(t, &dashboard{version: "1.0.0", ingest: "idle"}, func(c *Config) { c.AllowIdleIngest = true })
	if !r.OK {
		t.Fatalf("failed: %v", failed(r))
	}
}

func TestConfigurationIsCheckedBeforeAnyRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	for _, cfg := range []Config{
		{WebURL: srv.URL, Email: DefaultEmail, Password: password, Timeout: time.Second}, // http without AllowHTTP
		{WebURL: "https://demo.example/board", Email: DefaultEmail, Password: password, Timeout: time.Second},
		{WebURL: "https://user:pw@demo.example", Email: DefaultEmail, Password: password, Timeout: time.Second},
		{WebURL: "https://demo.example", Email: DefaultEmail, Timeout: time.Second},
		{WebURL: "ftp://demo.example", Email: DefaultEmail, Password: password, Timeout: time.Second},
		{WebURL: "https://demo.example", Email: DefaultEmail, Password: password},
	} {
		if _, err := Run(context.Background(), cfg, srv.Client().Transport); !errors.Is(err, ErrConfig) {
			t.Errorf("%+v: err = %v, want ErrConfig", cfg.WebURL, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("%d requests sent with a bad configuration", hits.Load())
	}
}
