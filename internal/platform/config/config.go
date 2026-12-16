// Package config loads service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config holds the settings shared by the ColdTrace binaries.
type Config struct {
	// Env is one of local, test, staging or production.
	Env string
	// HTTPAddr is the listen address of the HTTP server (host:port).
	HTTPAddr string
	// LogLevel is the minimum level written to the log.
	LogLevel slog.Level
	// LogFormat is "json" (default) or "text".
	LogFormat string
	// ShutdownTimeout bounds graceful shutdown after SIGINT/SIGTERM.
	ShutdownTimeout time.Duration
	// DatabaseURL is the PostgreSQL connection string. It is optional here;
	// binaries that need the database call RequireDatabase.
	DatabaseURL string

	// SessionMaxAge is the absolute lifetime of a browser session.
	SessionMaxAge time.Duration
	// SessionIdleTimeout ends a session unused for this long.
	SessionIdleTimeout time.Duration
	// CookieSecure marks the session cookie Secure (and __Host- prefixed).
	// It defaults to false only for local and test, and cannot be turned
	// off in staging or production.
	CookieSecure bool

	// MQTTURL is the broker used to provision device credentials
	// (tcp://, ssl:// or mqtts:// host:port). Optional; without it device
	// registration answers 503.
	MQTTURL string
	// MQTTAdminUsername / MQTTAdminPassword: a dynamic security admin.
	MQTTAdminUsername string
	MQTTAdminPassword string

	// IngestMQTTPassword is the password of the ingestor's broker account
	// (broker.IngestorUsername). Required by cmd/ingestor only.
	IngestMQTTPassword string
	// IngestBatchSize is the most readings written per transaction.
	IngestBatchSize int
	// IngestFlushInterval bounds how long a partial batch waits.
	IngestFlushInterval time.Duration

	// Evaluator settings (cmd/evaluator; see evaluator.Policy).
	EvalInterval         time.Duration
	EvalAllowedLateness  time.Duration
	EvalIdleTimeout      time.Duration
	EvalExpectedInterval time.Duration
	EvalBatch            int

	// Alerter settings (cmd/alerter; see alerts.EscalationPolicy).
	AlertInterval time.Duration
	AlertBatch    int
	// AlertEscalateAfter is the time since an alert opened at which it
	// reaches each escalation level (empty: never escalate).
	AlertEscalateAfter []time.Duration
	// Notify is "log" (default) or "mailbox" (email sandbox files in
	// NotifyMailboxDir).
	Notify           string
	NotifyMailboxDir string
	// NotifyMaxAttempts is the number of delivery attempts of one
	// notification job before it is dead-lettered.
	NotifyMaxAttempts int

	// AI summary drafts (internal/ai). AIProvider is "mock" (default,
	// deterministic drafts from the facts), "hosted" or "local" (an
	// OpenAI-compatible /chat/completions endpoint at AIBaseURL) or "off".
	// The API key is required for hosted and never logged.
	AIProvider    string
	AIBaseURL     string
	AIModel       string
	AIAPIKey      string
	AITimeout     time.Duration
	AIDailyDrafts int

	// RateLimitPerUser and RateLimitWritesPerUser are the API's request
	// budgets per signed-in user per minute (0 = no limit).
	RateLimitPerUser       int
	RateLimitWritesPerUser int

	// Telemetry is "none" (default) or "otlp": OpenTelemetry metrics and
	// traces exported over OTLP/HTTP to the endpoint in the standard
	// OTEL_EXPORTER_OTLP_* variables.
	Telemetry string
}

// RequireIngest reports what cmd/ingestor needs and is missing.
func (c Config) RequireIngest() error {
	var errs []error
	if err := c.RequireDatabase(); err != nil {
		errs = append(errs, err)
	}
	if c.MQTTURL == "" {
		errs = append(errs, errors.New("COLDTRACE_MQTT_URL: required (with the admin account that provisions the ingestor)"))
	}
	if c.IngestMQTTPassword == "" {
		errs = append(errs, errors.New("COLDTRACE_INGEST_MQTT_PASSWORD: required (16+ characters)"))
	}
	return errors.Join(errs...)
}

// RequireDatabase reports an error when no database URL is configured.
func (c Config) RequireDatabase() error {
	if c.DatabaseURL == "" {
		return errors.New("COLDTRACE_DATABASE_URL: required")
	}
	return nil
}

// Defaults returns the configuration used when no variables are set.
// The listen address is loopback-only so a local run is never exposed.
func Defaults() Config {
	return Config{
		Env:             "local",
		HTTPAddr:        "127.0.0.1:8080",
		LogLevel:        slog.LevelInfo,
		LogFormat:       "json",
		ShutdownTimeout: 10 * time.Second,

		SessionMaxAge:      12 * time.Hour,
		SessionIdleTimeout: 2 * time.Hour,

		IngestBatchSize:     500,
		IngestFlushInterval: 250 * time.Millisecond,

		EvalInterval:         5 * time.Second,
		EvalAllowedLateness:  5 * time.Minute,
		EvalIdleTimeout:      15 * time.Minute,
		EvalExpectedInterval: time.Minute,
		EvalBatch:            200,

		AlertInterval:      5 * time.Second,
		AlertBatch:         100,
		AlertEscalateAfter: []time.Duration{15 * time.Minute, time.Hour},
		Notify:             "log",
		NotifyMaxAttempts:  8,

		AIProvider:    "mock",
		AITimeout:     30 * time.Second,
		AIDailyDrafts: 50,

		RateLimitPerUser:       600,
		RateLimitWritesPerUser: 120,

		Telemetry: "none",
	}
}

// LookupFunc matches os.LookupEnv so tests can pass a map instead.
type LookupFunc func(key string) (string, bool)

// Load reads COLDTRACE_* variables through lookup and validates them.
// Every invalid variable is reported, not just the first one.
func Load(lookup LookupFunc) (Config, error) {
	cfg := Defaults()
	var errs []error

	if v, ok := get(lookup, "COLDTRACE_ENV"); ok {
		switch v {
		case "local", "test", "staging", "production":
			cfg.Env = v
		default:
			errs = append(errs, fmt.Errorf("COLDTRACE_ENV: must be local, test, staging or production, got %q", v))
		}
	}

	if v, ok := get(lookup, "COLDTRACE_HTTP_ADDR"); ok {
		if _, port, err := net.SplitHostPort(v); err != nil || port == "" {
			errs = append(errs, fmt.Errorf("COLDTRACE_HTTP_ADDR: must be host:port, got %q", v))
		} else {
			cfg.HTTPAddr = v
		}
	}

	if v, ok := get(lookup, "COLDTRACE_LOG_LEVEL"); ok {
		var level slog.Level
		if err := level.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("COLDTRACE_LOG_LEVEL: must be debug, info, warn or error, got %q", v))
		} else {
			cfg.LogLevel = level
		}
	}

	if v, ok := get(lookup, "COLDTRACE_LOG_FORMAT"); ok {
		switch strings.ToLower(v) {
		case "json", "text":
			cfg.LogFormat = strings.ToLower(v)
		default:
			errs = append(errs, fmt.Errorf("COLDTRACE_LOG_FORMAT: must be json or text, got %q", v))
		}
	}

	if v, ok := get(lookup, "COLDTRACE_SHUTDOWN_TIMEOUT"); ok {
		d, err := time.ParseDuration(v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("COLDTRACE_SHUTDOWN_TIMEOUT: must be a duration such as 10s, got %q", v))
		case d <= 0 || d > 5*time.Minute:
			errs = append(errs, fmt.Errorf("COLDTRACE_SHUTDOWN_TIMEOUT: must be between 0s and 5m, got %s", d))
		default:
			cfg.ShutdownTimeout = d
		}
	}

	if v, ok := get(lookup, "COLDTRACE_DATABASE_URL"); ok {
		// The URL is never echoed back: it usually carries a password.
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
			errs = append(errs, errors.New("COLDTRACE_DATABASE_URL: must be a postgres:// URL with a host"))
		} else if msg := databaseTLSProblem(cfg.Env, u); msg != "" {
			errs = append(errs, errors.New("COLDTRACE_DATABASE_URL: "+msg))
		} else {
			cfg.DatabaseURL = v
		}
	}

	errs = append(errs, loadSession(lookup, &cfg)...)
	errs = append(errs, loadMQTT(lookup, &cfg)...)
	errs = append(errs, loadIngest(lookup, &cfg)...)
	errs = append(errs, loadEval(lookup, &cfg)...)
	errs = append(errs, loadAlerts(lookup, &cfg)...)
	errs = append(errs, loadAI(lookup, &cfg)...)
	if v, ok := get(lookup, "COLDTRACE_OTEL"); ok {
		switch v {
		case "none", "otlp":
			cfg.Telemetry = v
		default:
			errs = append(errs, fmt.Errorf("COLDTRACE_OTEL: must be none or otlp, got %q", v))
		}
	}

	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// databaseTLSProblem explains why a database URL is refused in staging and
// production: outside loopback the connection must be encrypted, and libpq's
// default (prefer) silently falls back to plain text. Local and test runs
// accept any sslmode.
func databaseTLSProblem(env string, u *url.URL) string {
	if env != "staging" && env != "production" {
		return ""
	}
	if host := u.Hostname(); host == "localhost" || isLoopback(host) {
		return ""
	}
	switch mode := u.Query().Get("sslmode"); mode {
	case "require", "verify-ca", "verify-full":
		return ""
	case "":
		return fmt.Sprintf("%s needs sslmode=require, verify-ca or verify-full for a remote database", env)
	default:
		return fmt.Sprintf("%s needs sslmode=require, verify-ca or verify-full for a remote database, got %q", env, mode)
	}
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// get returns a trimmed value; empty values count as unset.
func get(lookup LookupFunc, key string) (string, bool) {
	v, ok := lookup(key)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	return v, v != ""
}

func loadSession(lookup LookupFunc, cfg *Config) []error {
	var errs []error
	if v, ok := get(lookup, "COLDTRACE_SESSION_MAX_AGE"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < 15*time.Minute || d > 7*24*time.Hour {
			errs = append(errs, fmt.Errorf("COLDTRACE_SESSION_MAX_AGE: must be a duration between 15m and 168h, got %q", v))
		} else {
			cfg.SessionMaxAge = d
		}
	}
	if v, ok := get(lookup, "COLDTRACE_SESSION_IDLE_TIMEOUT"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < 5*time.Minute {
			errs = append(errs, fmt.Errorf("COLDTRACE_SESSION_IDLE_TIMEOUT: must be a duration of at least 5m, got %q", v))
		} else {
			cfg.SessionIdleTimeout = d
		}
	}
	if cfg.SessionIdleTimeout > cfg.SessionMaxAge {
		errs = append(errs, errors.New("COLDTRACE_SESSION_IDLE_TIMEOUT: must not exceed COLDTRACE_SESSION_MAX_AGE"))
	}

	cfg.CookieSecure = cfg.Env != "local" && cfg.Env != "test"
	if v, ok := get(lookup, "COLDTRACE_COOKIE_SECURE"); ok {
		switch strings.ToLower(v) {
		case "true", "1":
			cfg.CookieSecure = true
		case "false", "0":
			if cfg.Env == "staging" || cfg.Env == "production" {
				errs = append(errs, fmt.Errorf("COLDTRACE_COOKIE_SECURE: cannot be false in %s", cfg.Env))
			} else {
				cfg.CookieSecure = false
			}
		default:
			errs = append(errs, fmt.Errorf("COLDTRACE_COOKIE_SECURE: must be true or false, got %q", v))
		}
	}
	return errs
}

func loadMQTT(lookup LookupFunc, cfg *Config) []error {
	var errs []error
	v, ok := get(lookup, "COLDTRACE_MQTT_URL")
	user, hasUser := get(lookup, "COLDTRACE_MQTT_ADMIN_USERNAME")
	pass, hasPass := lookup("COLDTRACE_MQTT_ADMIN_PASSWORD")
	if !ok {
		if hasUser {
			errs = append(errs, errors.New("COLDTRACE_MQTT_ADMIN_USERNAME: set without COLDTRACE_MQTT_URL"))
		}
		return errs
	}
	u, err := url.Parse(v)
	switch {
	case err != nil || u.Host == "" || u.User != nil:
		errs = append(errs, errors.New("COLDTRACE_MQTT_URL: must be scheme://host:port without credentials"))
	case u.Scheme != "tcp" && u.Scheme != "ssl" && u.Scheme != "mqtts":
		errs = append(errs, fmt.Errorf("COLDTRACE_MQTT_URL: scheme must be tcp, ssl or mqtts, got %q", u.Scheme))
	case u.Scheme == "tcp" && cfg.Env == "production":
		errs = append(errs, errors.New("COLDTRACE_MQTT_URL: production needs TLS (ssl:// or mqtts://)"))
	default:
		cfg.MQTTURL = v
	}
	if !hasUser {
		errs = append(errs, errors.New("COLDTRACE_MQTT_ADMIN_USERNAME: required with COLDTRACE_MQTT_URL"))
	}
	if !hasPass || pass == "" {
		errs = append(errs, errors.New("COLDTRACE_MQTT_ADMIN_PASSWORD: required with COLDTRACE_MQTT_URL"))
	}
	cfg.MQTTAdminUsername, cfg.MQTTAdminPassword = user, pass
	return errs
}

func loadIngest(lookup LookupFunc, cfg *Config) []error {
	var errs []error
	if v, ok := lookup("COLDTRACE_INGEST_MQTT_PASSWORD"); ok && v != "" {
		if len(v) < 16 {
			errs = append(errs, errors.New("COLDTRACE_INGEST_MQTT_PASSWORD: must be at least 16 characters"))
		} else {
			cfg.IngestMQTTPassword = v
		}
	}
	if v, ok := get(lookup, "COLDTRACE_INGEST_BATCH_SIZE"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 5000 {
			errs = append(errs, fmt.Errorf("COLDTRACE_INGEST_BATCH_SIZE: must be an integer between 1 and 5000, got %q", v))
		} else {
			cfg.IngestBatchSize = n
		}
	}
	if v, ok := get(lookup, "COLDTRACE_INGEST_FLUSH_INTERVAL"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < 10*time.Millisecond || d > 10*time.Second {
			errs = append(errs, fmt.Errorf("COLDTRACE_INGEST_FLUSH_INTERVAL: must be a duration between 10ms and 10s, got %q", v))
		} else {
			cfg.IngestFlushInterval = d
		}
	}
	return errs
}

func loadEval(lookup LookupFunc, cfg *Config) []error {
	var errs []error
	durations := []struct {
		name     string
		dst      *time.Duration
		min, max time.Duration
	}{
		{"COLDTRACE_EVAL_INTERVAL", &cfg.EvalInterval, 100 * time.Millisecond, 10 * time.Minute},
		{"COLDTRACE_EVAL_ALLOWED_LATENESS", &cfg.EvalAllowedLateness, 0, 24 * time.Hour},
		{"COLDTRACE_EVAL_IDLE_TIMEOUT", &cfg.EvalIdleTimeout, 0, 7 * 24 * time.Hour},
		{"COLDTRACE_EVAL_EXPECTED_INTERVAL", &cfg.EvalExpectedInterval, time.Minute, 24 * time.Hour},
	}
	for _, d := range durations {
		v, ok := get(lookup, d.name)
		if !ok {
			continue
		}
		parsed, err := time.ParseDuration(v)
		if err != nil || parsed < d.min || parsed > d.max {
			errs = append(errs, fmt.Errorf("%s: must be a duration between %s and %s, got %q", d.name, d.min, d.max, v))
			continue
		}
		*d.dst = parsed
	}
	if cfg.EvalExpectedInterval%time.Minute != 0 {
		errs = append(errs, errors.New("COLDTRACE_EVAL_EXPECTED_INTERVAL: must be a whole number of minutes"))
	}
	if cfg.EvalIdleTimeout < cfg.EvalAllowedLateness {
		errs = append(errs, errors.New("COLDTRACE_EVAL_IDLE_TIMEOUT: must be at least COLDTRACE_EVAL_ALLOWED_LATENESS"))
	}
	if v, ok := get(lookup, "COLDTRACE_EVAL_BATCH"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			errs = append(errs, fmt.Errorf("COLDTRACE_EVAL_BATCH: must be an integer between 1 and 10000, got %q", v))
		} else {
			cfg.EvalBatch = n
		}
	}
	return errs
}

func loadAlerts(lookup LookupFunc, cfg *Config) []error {
	var errs []error
	if v, ok := get(lookup, "COLDTRACE_ALERT_INTERVAL"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < 100*time.Millisecond || d > 10*time.Minute {
			errs = append(errs, fmt.Errorf("COLDTRACE_ALERT_INTERVAL: must be a duration between 100ms and 10m0s, got %q", v))
		} else {
			cfg.AlertInterval = d
		}
	}
	if v, ok := get(lookup, "COLDTRACE_ALERT_BATCH"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			errs = append(errs, fmt.Errorf("COLDTRACE_ALERT_BATCH: must be an integer between 1 and 1000, got %q", v))
		} else {
			cfg.AlertBatch = n
		}
	}
	if v, ok := get(lookup, "COLDTRACE_ALERT_ESCALATE_AFTER"); ok {
		// Checked further by alerts.EscalationPolicy.Validate in cmd/alerter.
		if v == "off" {
			cfg.AlertEscalateAfter = nil
		} else {
			var steps []time.Duration
			bad := false
			for _, part := range strings.Split(v, ",") {
				d, err := time.ParseDuration(strings.TrimSpace(part))
				if err != nil {
					bad = true
					break
				}
				steps = append(steps, d)
			}
			if bad {
				errs = append(errs, fmt.Errorf("COLDTRACE_ALERT_ESCALATE_AFTER: must be \"off\" or comma-separated durations such as 15m,1h, got %q", v))
			} else {
				cfg.AlertEscalateAfter = steps
			}
		}
	}
	if v, ok := get(lookup, "COLDTRACE_NOTIFY"); ok {
		switch v {
		case "log", "mailbox":
			cfg.Notify = v
		default:
			errs = append(errs, fmt.Errorf("COLDTRACE_NOTIFY: must be log or mailbox, got %q", v))
		}
	}
	if v, ok := get(lookup, "COLDTRACE_NOTIFY_MAILBOX_DIR"); ok {
		cfg.NotifyMailboxDir = v
	}
	if v, ok := get(lookup, "COLDTRACE_NOTIFY_MAX_ATTEMPTS"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 20 {
			errs = append(errs, fmt.Errorf("COLDTRACE_NOTIFY_MAX_ATTEMPTS: must be an integer between 1 and 20, got %q", v))
		} else {
			cfg.NotifyMaxAttempts = n
		}
	}
	if cfg.Notify == "mailbox" && cfg.NotifyMailboxDir == "" {
		errs = append(errs, errors.New("COLDTRACE_NOTIFY_MAILBOX_DIR: required when COLDTRACE_NOTIFY=mailbox"))
	}
	return errs
}

func loadAI(lookup LookupFunc, cfg *Config) []error {
	var errs []error
	if v, ok := get(lookup, "COLDTRACE_AI_PROVIDER"); ok {
		switch v {
		case "off", "mock", "hosted", "local":
			cfg.AIProvider = v
		default:
			errs = append(errs, fmt.Errorf("COLDTRACE_AI_PROVIDER: must be off, mock, hosted or local, got %q", v))
		}
	}
	if v, ok := get(lookup, "COLDTRACE_AI_BASE_URL"); ok {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			// The value is not echoed: it could carry credentials.
			errs = append(errs, errors.New("COLDTRACE_AI_BASE_URL: must be an http(s) URL without credentials"))
		} else {
			cfg.AIBaseURL = v
		}
	}
	if v, ok := get(lookup, "COLDTRACE_AI_MODEL"); ok {
		if len(v) > 200 {
			errs = append(errs, errors.New("COLDTRACE_AI_MODEL: must be at most 200 characters"))
		} else {
			cfg.AIModel = v
		}
	}
	if v, ok := lookup("COLDTRACE_AI_API_KEY"); ok && v != "" {
		cfg.AIAPIKey = v
	}
	if v, ok := get(lookup, "COLDTRACE_AI_TIMEOUT"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second || d > 2*time.Minute {
			errs = append(errs, fmt.Errorf("COLDTRACE_AI_TIMEOUT: must be a duration between 1s and 2m0s, got %q", v))
		} else {
			cfg.AITimeout = d
		}
	}
	if v, ok := get(lookup, "COLDTRACE_AI_DAILY_DRAFTS"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 10000 {
			errs = append(errs, fmt.Errorf("COLDTRACE_AI_DAILY_DRAFTS: must be an integer between 0 (no limit) and 10000, got %q", v))
		} else {
			cfg.AIDailyDrafts = n
		}
	}
	for _, lim := range []struct {
		name string
		dst  *int
	}{
		{"COLDTRACE_RATE_LIMIT_PER_USER", &cfg.RateLimitPerUser},
		{"COLDTRACE_RATE_LIMIT_WRITES_PER_USER", &cfg.RateLimitWritesPerUser},
	} {
		if v, ok := get(lookup, lim.name); ok {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 100000 {
				errs = append(errs, fmt.Errorf("%s: must be an integer between 0 (no limit) and 100000, got %q", lim.name, v))
			} else {
				*lim.dst = n
			}
		}
	}
	if cfg.AIProvider == "hosted" || cfg.AIProvider == "local" {
		if cfg.AIBaseURL == "" {
			errs = append(errs, fmt.Errorf("COLDTRACE_AI_BASE_URL: required when COLDTRACE_AI_PROVIDER=%s", cfg.AIProvider))
		}
		if cfg.AIModel == "" {
			errs = append(errs, fmt.Errorf("COLDTRACE_AI_MODEL: required when COLDTRACE_AI_PROVIDER=%s", cfg.AIProvider))
		}
	}
	if cfg.AIProvider == "hosted" {
		if cfg.AIAPIKey == "" {
			errs = append(errs, errors.New("COLDTRACE_AI_API_KEY: required when COLDTRACE_AI_PROVIDER=hosted"))
		}
		if strings.HasPrefix(cfg.AIBaseURL, "http://") {
			errs = append(errs, errors.New("COLDTRACE_AI_BASE_URL: a hosted provider needs https"))
		}
	}
	return errs
}
